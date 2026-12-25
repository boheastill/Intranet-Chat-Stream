package bus

// What a sender sends is what the reader sees. Three rules make that true:
//
//   - One push is one message. A file and the text that came with it stay
//     together; they used to be split into two messages.
//   - Nothing is changed or dropped quietly. The name of a file is shown as it
//     was given, in any language. A field this server does not know, a second
//     file or broken text is refused with an explanation. Most senders are
//     programs and AI agents: they believe a 201 and never look at the page.
//   - The answer says what was stored, so the sender can compare.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	helpHint = "How to send: GET /static/help.txt"

	// Longer than this and a text is a message of its own, not a caption.
	maxCaptionBytes = 10 * 1024

	maxFromChars = 40
)

var (
	// storeMu makes "find a free name, then take it" one step. Without it two
	// pushes in the same second could pick the same name and one was lost.
	storeMu sync.Mutex

	// lastTS is the newest timestamp given out per folder. IDs count seconds and
	// the list is sorted by them, so messages of the same second get the next
	// ones: they are shown in the order in which they arrived.
	lastTS = map[string]int64{}

	unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	dotsRe       = regexp.MustCompile(`\.{2,}`)
	lostTextRe   = regexp.MustCompile(`\?{4,}`)
)

// incoming is one message on its way into the store.
type incoming struct {
	Device   string
	From     string // who says so: a person, a program, an AI. Not proof.
	Channel  string
	Dir      string
	Filename string // as the sender gave it; empty for a text message
	Text     string // the message, or the caption of the file
}

// caption is what the name on disk cannot hold. It is kept next to the
// messages, in .meta/<id>.json, and only when there is something to keep.
type caption struct {
	Filename string `json:"filename,omitempty"`
	Text     string `json:"text,omitempty"` // of a file; a text message is its own file
	From     string `json:"from,omitempty"`
}

func metaPath(dir, name string) string {
	return filepath.Join(dir, ".meta", strings.TrimPrefix(name, "pinned_")+".json")
}

func removeMeta(dir, name string) { os.Remove(metaPath(dir, name)) }

// cleanDevice maps anything unknown to "pc". It only picks the icon.
func cleanDevice(device string) string {
	switch device {
	case "pc", "mobile", "ai", "web":
		return device
	}
	return "pc"
}

// cleanFilename is the name people see: the original without its folder and
// without invisible control characters.
func cleanFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name[strings.LastIndex(name, "/")+1:])
	if name == "" {
		return "unnamed_file"
	}
	return name
}

// diskName is the part of the message ID that comes from the filename. IDs go
// into addresses and command lines, so they are plain ASCII, short, and free of
// "..", which the path check refuses.
func diskName(name string) string {
	s := dotsRe.ReplaceAllString(unsafeNameRe.ReplaceAllString(name, "_"), ".")
	ext := filepath.Ext(s)
	if len(ext) > 16 {
		ext = ""
	}
	if stem := strings.TrimSuffix(s, ext); len(stem) > 80 {
		s = strings.TrimRight(stem[:80], ".") + ext
	}
	if s == "text.txt" {
		return "text_.txt" // "text.txt" is how the store marks a typed message
	}
	return s
}

// check refuses what would arrive differently from how it was meant.
func (in *incoming) check() error {
	in.From = strings.TrimSpace(in.From)
	if !utf8.ValidString(in.From) || strings.ContainsFunc(in.From, unicode.IsControl) || utf8.RuneCountInString(in.From) > maxFromChars {
		return fmt.Errorf("\"from\" is the name of the sender: one line of UTF-8, at most %d characters", maxFromChars)
	}
	if !utf8.ValidString(in.Text) || !utf8.ValidString(in.Filename) {
		return errors.New("the text or the filename is not valid UTF-8 and would arrive garbled. Save the text as a UTF-8 file and send that: curl -F \"text=<message.txt\"")
	}
	if in.Filename == "" && strings.TrimSpace(in.Text) == "" {
		return errors.New("nothing to send: give a text, a file, or both")
	}
	if in.Filename != "" && len(in.Text) > maxCaptionBytes {
		return fmt.Errorf("the text next to a file is limited to %d bytes, this one has %d. Send it as a message of its own", maxCaptionBytes, len(in.Text))
	}
	return nil
}

// put stores the message whose bytes are in the file tmp, and returns its ID.
func (in *incoming) put(tmp string) (string, error) {
	suffix := "text.txt"
	extra := caption{From: in.From}
	if in.Filename != "" {
		in.Filename = cleanFilename(in.Filename)
		suffix = diskName(in.Filename)
		if strings.TrimSpace(in.Text) == "" {
			in.Text = ""
		}
		if suffix != in.Filename || in.Text != "" {
			extra.Filename, extra.Text = in.Filename, in.Text
		}
	}

	storeMu.Lock()
	defer storeMu.Unlock()
	if err := os.MkdirAll(in.Dir, 0755); err != nil {
		return "", err
	}
	ts := uniqueTimestamp(in.Dir, max(time.Now().Unix(), lastTS[in.Dir]+1), in.Device, suffix)
	lastTS[in.Dir] = ts
	name := fmt.Sprintf("%d_%s_%s", ts, in.Device, suffix)
	if extra != (caption{}) {
		meta, _ := json.Marshal(extra)
		// Before the message itself, so nobody ever sees it without its name.
		if err := os.MkdirAll(filepath.Join(in.Dir, ".meta"), 0755); err != nil {
			return "", err
		}
		if err := os.WriteFile(metaPath(in.Dir, name), meta, 0644); err != nil {
			removeMeta(in.Dir, name)
			return "", err
		}
	}
	if err := os.Rename(tmp, filepath.Join(in.Dir, name)); err != nil {
		removeMeta(in.Dir, name)
		return "", err
	}
	if in.Channel != "" {
		return in.Channel + "/" + name, nil
	}
	return name, nil
}

// receipt is the answer to a push: the message as it was stored.
type receipt struct {
	Status   string `json:"status"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Filename string `json:"filename,omitempty"`
	Text     string `json:"text,omitempty"` // the first 200 characters
	Chars    int    `json:"text_chars"`
	Bytes    int64  `json:"bytes"`
	Channel  string `json:"channel"`
	Device   string `json:"device"`
	From     string `json:"from,omitempty"`
	Warning  string `json:"warning,omitempty"`
}

// deliver stores the message, tells everyone, and answers the sender.
func (in *incoming) deliver(w http.ResponseWriter, r *http.Request, tmp string, size int64) {
	_, err := os.Stat(in.Dir)
	newChannel := os.IsNotExist(err)

	id, err := in.put(tmp)
	if err != nil {
		log.Printf("PUSH FAILED: %v", err)
		http.Error(w, "Failed to store the message", http.StatusInternalServerError)
		return
	}
	log.Printf("[%s] PUSH SUCCESS: device=%s, id=%s, size=%s", getClientIP(r), in.Device, id, formatSize(size))

	cleanupOldFiles()
	warmThumb(id)
	broadcaster.Broadcast(in.Channel, fmt.Sprintf("data: {\"event\":\"new_msg\",\"channel\":\"%s\",\"id\":\"%s\"}\n\n", in.Channel, id))

	a := receipt{Status: "success", ID: id, Type: "text", Filename: in.Filename, Text: in.Text,
		Chars: utf8.RuneCountInString(in.Text), Bytes: size, Channel: in.Channel, Device: in.Device, From: in.From}
	if in.Filename != "" {
		a.Type = "file"
	}
	if a.Chars > 200 {
		a.Text = string([]rune(a.Text)[:200]) + "…"
	}
	var warnings []string
	if lostTextRe.MatchString(in.Text + "\n" + in.Filename + "\n" + in.From) {
		warnings = append(warnings, "there is a run of question marks in it. If you did not write those, your shell replaced characters it could not encode: delete this message and send the text from a UTF-8 file")
	}
	if newChannel {
		warnings = append(warnings, fmt.Sprintf("channel %q did not exist and was created. The user sees the main channel first", in.Channel))
	}
	a.Warning = strings.Join(warnings, "; ")
	writeJSON(w, http.StatusCreated, a)
}

// readPush understands multipart, urlencoded and JSON. It returns the uploaded
// file, if there is one.
func readPush(r *http.Request) (*incoming, *multipart.FileHeader, error) {
	// Beyond 4 MB a file waits on disk: the machine has little memory.
	if err := r.ParseMultipartForm(4 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return nil, nil, fmt.Errorf("request too large or not a valid form (%v)", err)
	}
	fields := map[string]string{}
	set := func(key, value string) error {
		if old, ok := fields[key]; ok && old != value {
			return fmt.Errorf("field %q was sent twice", key)
		}
		fields[key] = value
		return nil
	}
	for key, values := range r.Form {
		for _, value := range values {
			if err := set(key, value); err != nil {
				return nil, nil, err
			}
		}
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
		if err != nil {
			return nil, nil, err
		}
		if !utf8.Valid(body) {
			return nil, nil, errors.New("the JSON is not valid UTF-8 and would arrive garbled")
		}
		var sent map[string]string
		if err := json.Unmarshal(body, &sent); err != nil {
			return nil, nil, errors.New("the JSON must be one object with text values, like {\"text\":\"…\"}")
		}
		for key, value := range sent {
			if err := set(key, value); err != nil {
				return nil, nil, err
			}
		}
	}
	for key := range fields {
		switch key {
		case "text", "from", "device", "channel", "token":
		case "file":
			return nil, nil, errors.New("\"file\" came as a text, not as a file. With curl write file=@path, with the @")
		default:
			if len(key) > 40 {
				key = strings.ToValidUTF8(key[:40], "") + "…"
			}
			return nil, nil, fmt.Errorf("unknown field %q. The fields are text, file, from, device, channel", key)
		}
	}

	// There is one file at most, so what its field is called does not matter.
	var file *multipart.FileHeader
	if r.MultipartForm != nil {
		for _, files := range r.MultipartForm.File {
			for _, f := range files {
				if file != nil {
					return nil, nil, errors.New("one file per push. Send the others in pushes of their own")
				}
				file = f
			}
		}
	}

	in := &incoming{Device: cleanDevice(fields["device"]), From: fields["from"], Text: fields["text"]}
	if file != nil {
		in.Filename = file.Filename
	}
	var err error
	if in.Channel, in.Dir, err = channelDir(fields["channel"]); err != nil {
		return nil, nil, err
	}
	return in, file, in.check()
}

// handlePush stores one message: a text, or a file with an optional caption.
func handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFileSize)
	in, file, err := readPush(r)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		http.Error(w, "Nothing was sent: "+err.Error()+". "+helpHint, http.StatusBadRequest)
		return
	}

	var src io.Reader = strings.NewReader(in.Text)
	if file != nil {
		f, err := file.Open()
		if err != nil {
			http.Error(w, "Failed to read the file", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		src = f
	}
	tmp, size, err := writeTemp(src)
	if err != nil {
		http.Error(w, "Failed to store the message", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp) // no-op once it has been moved into place
	in.deliver(w, r, tmp, size)
}
