package bus

import (
	"net/http/httptest"
	"net/url"
	"testing"
)

// A bad channel name must be refused. It used to mean "the main channel", so a
// typo put the message somewhere else and still answered with success.
func TestBadChannelIsRefusedEverywhere(t *testing.T) {
	listStore(t)
	for _, c := range []string{"..", ".", "...", "a/b", "a\\b", ".chunks", ".meta", "a b", "中文"} {
		if _, _, err := channelDir(c); err == nil {
			t.Errorf("channel %q was accepted", c)
		}
		w := httptest.NewRecorder()
		handleList(w, httptest.NewRequest("GET", "/api/list?channel="+url.QueryEscape(c), nil))
		if w.Code != 400 {
			t.Errorf("list %q: want 400, got %d", c, w.Code)
		}
	}
	for _, c := range []string{"work", "client-work", "lab_1", "a.b"} {
		if name, _, err := channelDir(c); name != c || err != nil {
			t.Errorf("channel %q: got %q, %v", c, name, err)
		}
	}
}
