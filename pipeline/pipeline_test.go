package pipeline

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ics/ai"
	"ics/knowledge"
)

// fakeAI records the questions it gets, and blows up on one of them.
type fakeAI struct{ got []string }

func (f *fakeAI) Name() string { return "fake" }

func (f *fakeAI) Process(_ context.Context, msg ai.Message, _ []ai.Entry) (*ai.Response, error) {
	if msg.Content == "@ds boom" {
		panic("boom")
	}
	f.got = append(f.got, msg.Content)
	return &ai.Response{Text: "ok"}, nil
}

// Runs the real SSE loop against a fake bus and records what gets answered.
func TestOnlyTypedMessagesReachTheAI(t *testing.T) {
	files := map[string]string{
		"1700000001_mobile_photo.jpg":   "\xff\xd8\xff@ds secret pixels",
		"1700000002_pc_notes.txt":       "@ds a file, not a message",
		"1700000003_ai_text.txt":        "@ds the AI must not talk to itself",
		"1700000004_pc_text.txt":        "just a note",
		"1700000005_pc_text.txt":        "@ds " + strings.Repeat("长", 5000),
		"work/1700000006_web_text.txt":  "@ds boom",
		"work/1700000007_pc_text.txt":   "@ds after the crash",
		"1700000008_pc_text.txt_ai.txt": "@ds",
	}
	order := []string{"1700000001_mobile_photo.jpg", "1700000002_pc_notes.txt", "1700000003_ai_text.txt",
		"1700000004_pc_text.txt", "1700000005_pc_text.txt", "work/1700000006_web_text.txt",
		"work/1700000007_pc_text.txt", "1700000008_pc_text.txt_ai.txt"}

	var downloads []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/stream", func(w http.ResponseWriter, r *http.Request) {
		for _, id := range order {
			fmt.Fprintf(w, "data: {\"event\":\"new_msg\",\"channel\":\"\",\"id\":%q}\n\n", id)
		}
	})
	mux.HandleFunc("/api/download/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/download/")
		downloads = append(downloads, id)
		// Two writes: what arrives in the first network read is not everything.
		body := files[id]
		fmt.Fprint(w, body[:len(body)/2])
		w.(http.Flusher).Flush()
		fmt.Fprint(w, body[len(body)/2:])
	})
	mux.HandleFunc("/api/push", func(w http.ResponseWriter, r *http.Request) {})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	busStreamURL, busPushURL, busDownloadURL = srv.URL+"/api/stream", srv.URL+"/api/push", srv.URL+"/api/download/"
	seen = map[string]bool{}
	kb, _ = knowledge.New(filepath.Join(t.TempDir(), "knowledge.json"))
	asked := &fakeAI{}
	backends = map[string]ai.Backend{"template": ai.NewTemplate(), "deepseek": asked}

	if err := listenSSE(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(downloads, " "); got !=
		"1700000004_pc_text.txt 1700000005_pc_text.txt work/1700000006_web_text.txt work/1700000007_pc_text.txt" {
		t.Errorf("only typed messages may be read by the pipeline, it read: %s", got)
	}
	if len(asked.got) != 2 || asked.got[0] != files["1700000005_pc_text.txt"] || asked.got[1] != "@ds after the crash" {
		t.Errorf("the AI must get whole questions, and survive its own panic; got %d", len(asked.got))
	}
}
