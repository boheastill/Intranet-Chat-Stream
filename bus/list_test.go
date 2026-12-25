package bus

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func listStore(t *testing.T) {
	t.Helper()
	old := filesDir
	filesDir = t.TempDir()
	t.Cleanup(func() { filesDir = old })
}

func getList(tag string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/api/list", nil)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	handleList(w, r)
	return w
}

// The UI polls every 3 seconds. An unchanged list must cost nothing to receive;
// any change at all must be delivered in full.
func TestListAnswers304UntilSomethingChanges(t *testing.T) {
	listStore(t)
	path := filepath.Join(filesDir, "1700000000_pc_text.txt")
	os.WriteFile(path, []byte("one"), 0644)

	first := getList("")
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" {
		t.Fatalf("want 200 with an ETag, got %d %q", first.Code, tag)
	}
	var msgs []Message
	if err := json.Unmarshal(first.Body.Bytes(), &msgs); err != nil || len(msgs) != 1 || msgs[0].Content != "one" {
		t.Fatalf("bad body: %v %s", err, first.Body)
	}

	for _, sent := range []string{tag, strings.TrimPrefix(tag, "W/")} { // proxies may rewrite weak/strong
		same := getList(sent)
		if same.Code != 304 || same.Body.Len() != 0 {
			t.Errorf("unchanged list (%s): want empty 304, got %d with %d bytes", sent, same.Code, same.Body.Len())
		}
		if same.Header().Get("X-Quota-Used") == "" {
			t.Error("quota headers must still be there on a 304")
		}
	}

	changes := map[string]func(){
		"new message": func() { os.WriteFile(filepath.Join(filesDir, "1700000001_pc_text.txt"), []byte("two"), 0644) },
		"pin":         func() { os.Rename(path, filepath.Join(filesDir, "pinned_1700000000_pc_text.txt")) },
		"delete":      func() { os.Remove(filepath.Join(filesDir, "1700000001_pc_text.txt")) },
	}
	for _, name := range []string{"new message", "pin", "delete"} {
		changes[name]()
		w := getList(tag)
		if w.Code != 200 {
			t.Errorf("%s: want 200, got %d", name, w.Code)
		}
		tag = w.Header().Get("ETag")
	}
}

// Long texts are cut at 10 KB. The cut must be flagged, and must never split a
// multi-byte character.
func TestLongTextIsFlaggedAndCutCleanly(t *testing.T) {
	listStore(t)
	for pad := 0; pad < 3; pad++ { // shift the cut across all three bytes of 中
		os.WriteFile(filepath.Join(filesDir, "1700000000_pc_text.txt"),
			[]byte(strings.Repeat("a", pad)+strings.Repeat("中", 5000)), 0644)
		var msgs []Message
		json.Unmarshal(getList("").Body.Bytes(), &msgs)
		m := msgs[0]
		if !m.Truncated {
			t.Fatal("a cut message must say so")
		}
		if strings.ContainsRune(m.Content, utf8.RuneError) {
			t.Errorf("pad %d: the cut split a character", pad)
		}
	}
	os.WriteFile(filepath.Join(filesDir, "1700000000_pc_text.txt"), []byte("short"), 0644)
	if body := getList("").Body.String(); strings.Contains(body, "truncated") {
		t.Errorf("short messages must not carry the flag: %s", body)
	}
}

func TestWriteIntoStoreLeavesNoTempFile(t *testing.T) {
	listStore(t)
	dst := filepath.Join(filesDir, "1700000000_pc_text.txt")
	if n, err := writeIntoStore(dst, strings.NewReader("hello")); err != nil || n != 5 {
		t.Fatalf("write: %d %v", n, err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "hello" {
		t.Errorf("content: %q", b)
	}
	if left, _ := os.ReadDir(chunksRoot()); len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

// Messages of the same second keep their places when one of them is pinned.
func TestListOrderIgnoresThePin(t *testing.T) {
	listStore(t)
	for _, name := range []string{"1700000000_ai_text.txt", "1700000000_mobile_text.txt", "1700000000_pc_text.txt", "1700000005_pc_text.txt"} {
		os.WriteFile(filepath.Join(filesDir, name), []byte(name), 0644)
	}
	order := func() string {
		var msgs []Message
		json.Unmarshal(getList("").Body.Bytes(), &msgs)
		var got []string
		for _, m := range msgs {
			got = append(got, m.Content)
		}
		return strings.Join(got, " ")
	}
	before := order()
	if !strings.HasPrefix(before, "1700000005_") {
		t.Fatalf("newest first, got %s", before)
	}
	for _, name := range []string{"1700000000_ai_text.txt", "1700000000_mobile_text.txt", "1700000000_pc_text.txt"} {
		os.Rename(filepath.Join(filesDir, name), filepath.Join(filesDir, "pinned_"+name))
		if after := order(); after != before {
			t.Errorf("pinning %s changed the order\n%s\n%s", name, before, after)
		}
	}
}
