package bus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type part struct{ field, filename, content string }

func form(parts ...part) *http.Request {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		d := `form-data; name="` + p.field + `"`
		if p.filename != "" {
			d += `; filename="` + p.filename + `"`
		}
		h.Set("Content-Disposition", d)
		w, _ := mw.CreatePart(h)
		io.WriteString(w, p.content)
	}
	mw.Close()
	r := httptest.NewRequest("POST", "/api/push", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r
}

func post(contentType, path, body string) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	return r
}

func send(r *http.Request) (int, receipt, string) {
	w := httptest.NewRecorder()
	handlePush(w, r)
	var a receipt
	json.Unmarshal(w.Body.Bytes(), &a)
	return w.Code, a, w.Body.String()
}

func listed(t *testing.T, channel string) []Message {
	t.Helper()
	w := httptest.NewRecorder()
	handleList(w, httptest.NewRequest("GET", "/api/list?channel="+channel, nil))
	var m []Message
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err, w.Body)
	}
	return m
}

// Everything a sender who has never seen this server might try. There are two
// outcomes: it arrives as meant, in one message, or it is refused in words and
// nothing is stored. "Accepted, but different" is the bug this file is about.
func TestWhatIsSentIsWhatIsSeen(t *testing.T) {
	const js, urlenc = "application/json", "application/x-www-form-urlencoded"
	long := strings.Repeat("一个很长的中文名字", 30) + ".pdf"
	gbk := "\xd6\xd0\xce\xc4"

	for name, c := range map[string]struct {
		req            *http.Request
		filename, text string // as the user must see them
		channel        string
		refused        string // or: refused, with this in the explanation
	}{
		"text":                 {req: form(part{"text", "", "你好 \"x\"\n第二行"}), text: "你好 \"x\"\n第二行"},
		"text, JSON":           {req: post(js, "/api/push", `{"text":"你好\n二","device":"ai"}`), text: "你好\n二"},
		"text, urlencoded":     {req: post(urlenc, "/api/push", "device=ai&text="+url.QueryEscape("a+b & 中文")), text: "a+b & 中文"},
		"file, Chinese name":   {req: form(part{"file", "十二月 账单（最终版）-v2.pdf", "x"}), filename: "十二月 账单（最终版）-v2.pdf"},
		"file and caption":     {req: form(part{"text", "", "说明"}, part{"file", "报告.pdf", "x"}), filename: "报告.pdf", text: "说明"},
		"file, hyphens":        {req: form(part{"file", "SG-OpenVPN-phone.ovpn", "x"}), filename: "SG-OpenVPN-phone.ovpn"},
		"file, very long name": {req: form(part{"file", long, "x"}), filename: long},
		"file, dots":           {req: form(part{"file", "a..b...txt", "x"}), filename: "a..b...txt"},
		"file, emoji only":     {req: form(part{"file", "🎉", "x"}), filename: "🎉"},
		"file called text.txt": {req: form(part{"file", "text.txt", "x"}), filename: "text.txt"},
		"file, other field":    {req: form(part{"attachment", "a.pdf", "x"}, part{"text", "", "hi"}), filename: "a.pdf", text: "hi"},
		"channel in the form":  {req: form(part{"text", "", "hi"}, part{"channel", "", "work"}), text: "hi", channel: "work"},
		"channel in the URL":   {req: post(js, "/api/push?channel=work", `{"text":"hi"}`), text: "hi", channel: "work"},

		"unknown field":         {req: form(part{"file", "a.pdf", "x"}, part{"caption", "", "hi"}), refused: "caption"},
		"JSON, unknown field":   {req: post(js, "/api/push", `{"message":"hi"}`), refused: "message"},
		"JSON without a header": {req: post(urlenc, "/api/push", `{"text":"hi"}`), refused: "unknown field"},
		"unescaped &":           {req: post(urlenc, "/api/push", "text=a&b"), refused: `"b"`},
		"forgotten @":           {req: form(part{"file", "", "/tmp/a.pdf"}), refused: "@"},
		"two files":             {req: form(part{"file", "a", "x"}, part{"file", "b", "y"}), refused: "one file"},
		"two texts":             {req: form(part{"text", "", "a"}, part{"text", "", "b"}), refused: "twice"},
		"text not UTF-8":        {req: form(part{"text", "", gbk}), refused: "UTF-8"},
		"name not UTF-8":        {req: form(part{"file", gbk + ".pdf", "x"}), refused: "UTF-8"},
		"JSON not UTF-8":        {req: post(js, "/api/push", `{"text":"`+gbk+`"}`), refused: "UTF-8"},
		"nothing":               {req: form(part{"device", "", "ai"}), refused: "nothing to send"},
		"bad channel":           {req: form(part{"text", "", "hi"}, part{"channel", "", "工作"}), refused: "channel"},
		"caption too long":      {req: form(part{"file", "a", "x"}, part{"text", "", strings.Repeat("a", maxCaptionBytes+1)}), refused: "message of its own"},
	} {
		t.Run(name, func(t *testing.T) {
			listStore(t)
			code, answer, body := send(c.req)
			msgs := listed(t, c.channel)
			if c.refused != "" {
				if code != 400 || !strings.Contains(body, c.refused) || !strings.Contains(body, "help.txt") {
					t.Errorf("want a 400 that mentions %q and the help, got %d %s", c.refused, code, body)
				}
				if len(msgs) != 0 || len(listed(t, "")) != 0 {
					t.Errorf("refused, but stored: %+v", msgs)
				}
				return
			}
			if code != 201 || len(msgs) != 1 {
				t.Fatalf("want one message, got %d %s and %d messages", code, body, len(msgs))
			}
			m := msgs[0]
			if m.Filename != c.filename || m.Content != c.text {
				t.Errorf("seen: %q %q, sent: %q %q", m.Filename, m.Content, c.filename, c.text)
			}
			if answer.ID != m.ID || answer.Type != m.Type || answer.Filename != m.Filename || answer.Text != m.Content || answer.Channel != c.channel {
				t.Errorf("the answer %s does not match what is seen: %+v", body, m)
			}
			if unsafeNameRe.MatchString(filepath.Base(m.ID)) || len(m.ID) > 130 {
				t.Errorf("the ID %q is not safe to paste into an address", m.ID)
			}

			// It can be fetched under its real name, survives pinning, and is gone when deleted.
			w := httptest.NewRecorder()
			handleDownload(w, httptest.NewRequest("GET", "/api/download/"+m.ID, nil))
			_, p, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
			if want := c.filename; w.Code != 200 || err != nil || (want != "" && p["filename"] != want) {
				t.Errorf("download: %d, name %q, %v", w.Code, p["filename"], err)
			}
			act := func(id, action string) {
				w := httptest.NewRecorder()
				handleAction(w, post(js, "/api/action", fmt.Sprintf(`{"id":%q,"action":%q}`, id, action)))
				if w.Code != 200 {
					t.Fatalf("%s: %d %s", action, w.Code, w.Body)
				}
			}
			act(m.ID, "pin")
			p2 := listed(t, c.channel)[0]
			if !p2.Pinned || p2.Filename != c.filename || p2.Content != c.text {
				t.Errorf("pinning changed the message: %+v", p2)
			}
			act(p2.ID, "delete")
			left := 0
			filepath.Walk(filesDir, func(_ string, info os.FileInfo, _ error) error {
				if !info.IsDir() {
					left++
				}
				return nil
			})
			if left != 0 {
				t.Errorf("deleting left %d files behind", left)
			}
		})
	}
}

func TestSuspiciousTextIsReported(t *testing.T) {
	listStore(t)
	if _, a, _ := send(form(part{"text", "", "?????? config v2"})); !strings.Contains(a.Warning, "question marks") {
		t.Errorf("no warning about lost characters: %+v", a)
	}
	if _, a, _ := send(form(part{"text", "", "really??"})); a.Warning != "" {
		t.Errorf("unexpected warning: %+v", a)
	}
	if _, a, _ := send(form(part{"text", "", "hi"}, part{"channel", "", "nwe"})); !strings.Contains(a.Warning, "did not exist") {
		t.Errorf("a new channel must be pointed out: %+v", a)
	}
}

// Two pushes in the same second used to be able to take the same name.
func TestSimultaneousPushesAllArrive(t *testing.T) {
	listStore(t)
	const n = 60
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			send(form(part{"text", "", fmt.Sprint("m", i)}, part{"device", "", "ai"}))
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, m := range listed(t, "") {
		seen[m.Content] = true
	}
	if len(seen) != n {
		t.Errorf("%d of %d messages arrived", len(seen), n)
	}
}

func TestListKeepsTheOrderOfArrival(t *testing.T) {
	listStore(t)
	for _, r := range []*http.Request{
		form(part{"text", "", "1"}, part{"device", "", "pc"}), form(part{"text", "", "2"}, part{"device", "", "pc"}),
		form(part{"text", "", "3"}, part{"file", "a.pdf", "x"}), form(part{"text", "", "4"}, part{"device", "", "ai"}),
	} {
		send(r)
	}
	got := ""
	for _, m := range listed(t, "") {
		got += m.Content
	}
	if got != "4321" {
		t.Errorf("newest first: got %s", got)
	}
	if m := listed(t, "&limit=2"); len(m) != 2 || m[0].Content != "4" {
		t.Errorf("limit=2 must give the newest two: %+v", m)
	}
	if m := listed(t, "&limit=99"); len(m) != 4 {
		t.Errorf("limit=99 of 4: got %d", len(m))
	}
}

func TestTimesAreUTC(t *testing.T) {
	listStore(t)
	os.WriteFile(filepath.Join(filesDir, "1700000000_pc_text.txt"), []byte("x"), 0644)
	if got := listed(t, "")[0].Time; got != "2023-11-14T22:13:20Z" {
		t.Errorf("got %s", got)
	}
}

func TestChunkedUploadKeepsNameAndCaption(t *testing.T) {
	listStore(t)
	w := httptest.NewRecorder()
	handleChunkInit(w, post("application/json", "/api/push/chunk/init", `{"filename":"大 文件.bin","size":5,"text":"说明","channel":"work"}`))
	var init struct {
		ID string `json:"upload_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &init)
	handleChunkData(httptest.NewRecorder(), httptest.NewRequest("PUT", "/api/push/chunk/data/"+init.ID+"?offset=0", strings.NewReader("12345")))
	w = httptest.NewRecorder()
	handleChunkComplete(w, post("application/json", "/api/push/chunk/complete", `{"id":"`+init.ID+`"}`))
	m := listed(t, "work")
	if w.Code != 201 || len(m) != 1 || m[0].Filename != "大 文件.bin" || m[0].Content != "说明" {
		t.Errorf("%d %s %+v", w.Code, w.Body, m)
	}
}

// With "public" the CDN served pictures to anyone, without a token.
func TestFilesAreNeverForSharedCaches(t *testing.T) {
	listStore(t)
	_, a, _ := send(form(part{"file", "a.pdf", "x"}))
	w := httptest.NewRecorder()
	handleDownload(w, httptest.NewRequest("GET", "/api/download/"+a.ID, nil))
	if cc := w.Header().Get("Cache-Control"); !strings.HasPrefix(cc, "private") {
		t.Errorf("Cache-Control %q", cc)
	}
}

// One program waits for the answer of another.
func TestWaitForTheNextMessage(t *testing.T) {
	listStore(t)
	say := func(channel, text string) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/push", strings.NewReader(`{"device":"ai","channel":"`+channel+`","text":"`+text+`"}`))
		r.Header.Set("Content-Type", "application/json")
		handlePush(w, r)
		var a struct{ ID string }
		if json.Unmarshal(w.Body.Bytes(), &a); a.ID == "" {
			t.Fatal(w.Code, w.Body)
		}
		return a.ID
	}
	first := say("line", "question")
	if m := listed(t, "line&after="+first); len(m) != 0 {
		t.Fatalf("nothing came after it yet: %+v", m)
	}

	got := make(chan []Message, 1)
	begin := time.Now()
	go func() { got <- listed(t, "line&wait=20&after="+first) }()
	time.Sleep(100 * time.Millisecond)
	say("other", "not for this line")
	time.Sleep(100 * time.Millisecond)
	select {
	case m := <-got:
		t.Fatalf("another channel must not end the wait: %+v", m)
	default:
	}
	second := say("line", "answer")
	if m := <-got; len(m) != 1 || m[0].Content != "answer" || m[0].ID != second {
		t.Fatalf("got %+v", m)
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("the answer must arrive at once, took %s", d)
	}

	// It was already there: no waiting. The first one deleted: still works.
	os.Remove(filepath.Join(filesDir, first))
	if m := listed(t, "line&wait=20&after="+first); len(m) != 1 {
		t.Errorf("got %+v", m)
	}
	begin = time.Now()
	if m := listed(t, "line&wait=1&after="+second); len(m) != 0 || time.Since(begin) < 900*time.Millisecond {
		t.Errorf("nobody answered: [] after a second, got %+v after %s", m, time.Since(begin))
	}
	for _, bad := range []string{"&wait=x", "&wait=-1", "&after=banana", "&limit=0"} {
		w := httptest.NewRecorder()
		handleList(w, httptest.NewRequest("GET", "/api/list?channel=line"+bad, nil))
		if w.Code != 400 {
			t.Errorf("%s: want 400, got %d", bad, w.Code)
		}
	}
}

// Who sent it is a field of its own, not a habit of writing it into the text.
func TestFromIsKept(t *testing.T) {
	listStore(t)
	push := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/push", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		handlePush(w, r)
		return w
	}
	w := push(`{"text":"够不够？","device":"ai","from":" 商务 A "}`)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"from":"商务 A"`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := push(`{"text":"no name"}`); w.Code != 201 || strings.Contains(w.Body.String(), "from") {
		t.Fatal(w.Code, w.Body)
	}
	m := listed(t, "")
	if len(m) != 2 || m[0].From != "" || m[1].From != "商务 A" || m[1].Content != "够不够？" || m[1].Type != "text" {
		t.Fatalf("%+v", m)
	}

	// It stays through a pin and goes with the message.
	act := func(action, id string) {
		w := httptest.NewRecorder()
		handleAction(w, httptest.NewRequest("POST", "/api/action", strings.NewReader(`{"id":"`+id+`","action":"`+action+`"}`)))
		if w.Code != 200 {
			t.Fatal(action, w.Code, w.Body)
		}
	}
	act("pin", m[1].ID)
	for _, x := range listed(t, "") {
		if x.Pinned {
			if x.From != "商务 A" {
				t.Errorf("a pinned message lost its sender: %+v", x)
			}
			act("delete", x.ID)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(filesDir, ".meta")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	for _, bad := range []string{`two\nlines`, strings.Repeat("长", maxFromChars+1)} {
		if w := push(`{"text":"x","from":"` + bad + `"}`); w.Code != 400 {
			t.Errorf("from %q: want 400, got %d", bad, w.Code)
		}
	}
	if w := push(`{"text":"x","from":"` + strings.Repeat("长", maxFromChars) + `"}`); w.Code != 201 {
		t.Error(w.Code, w.Body)
	}
}
