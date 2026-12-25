package bus

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// handleList lists all messages in chronological order (newest first) and returns storage capacity headers.
func handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	channel, targetDir := getChannelDir(r)

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			w.Header().Set("X-Quota-Used", "0")
			w.Header().Set("X-Quota-Limit", strconv.FormatInt(maxDirSize, 10))
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode([]Message{})
			return
		}
		http.Error(w, "Failed to read storage directory", http.StatusInternalServerError)
		return
	}

	// Calculate total global size
	var totalSize int64
	filepath.Walk(filesDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			totalSize += info.Size()
		}
		return nil
	})

	messages := make([]Message, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		msg, err := parseFilename(entry.Name(), targetDir)
		if err != nil {
			// Skip files that do not match the expected pattern
			continue
		}
		if channel != "" {
			msg.ID = channel + "/" + msg.ID
		}
		messages = append(messages, *msg)
	}

	// Sort chronologically (newest timestamp first)
	sort.Slice(messages, func(i, j int) bool {
		// Extract numeric timestamp from ID to sort securely
		a, b := getTimestampFromID(messages[i].ID), getTimestampFromID(messages[j].ID)
		if a != b {
			return a > b
		}
		// Same second: any fixed order will do, as long as it ignores the pin.
		// Without this, pinning a message made it swap places with its neighbour.
		return unpinnedID(messages[i].ID) > unpinnedID(messages[j].ID)
	})

	w.Header().Set("X-Quota-Used", strconv.FormatInt(totalSize, 10))
	w.Header().Set("X-Quota-Limit", strconv.FormatInt(maxDirSize, 10))

	// The web UI polls this every 3 seconds and the answer is almost always "same
	// as before". Say exactly that (304, no body): resending ~360 KB each time
	// cost an open phone ~400 MB an hour, plus a JSON parse every 3 s.
	body, err := json.Marshal(messages)
	if err != nil {
		http.Error(w, "Failed to encode messages", http.StatusInternalServerError)
		return
	}
	// Weak on purpose: proxies recompress the body, which voids a strong tag.
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))[:18] + `"`
	w.Header().Set("ETag", "W/"+tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if strings.TrimPrefix(r.Header.Get("If-None-Match"), "W/") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(append(body, '\n'))
}

// handlePush creates a new text message or uploads a file, then cleans up space.
func handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit request size to prevent memory exhaustion
	r.Body = http.MaxBytesReader(w, r.Body, maxFileSize)
	// Accept both multipart/form-data and application/x-www-form-urlencoded.
	// For the latter ParseMultipartForm returns http.ErrNotMultipart, but ParseForm
	// has already populated r.Form, so a plain urlencoded text push still works.
	if err := r.ParseMultipartForm(32 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) { // 32MB in-memory buffer
		http.Error(w, "Request too large or invalid multipart form", http.StatusBadRequest)
		return
	}

	device := r.FormValue("device")
	if device != "pc" && device != "mobile" && device != "ai" && device != "web" {
		device = "pc" // Default
	}

	now := time.Now().Unix()
	var createdID string
	var pushSize int64

	channel, targetDir := getChannelDir(r)
	if channel != "" {
		os.MkdirAll(targetDir, 0755)
	}

	// 1. Check for text push
	textVal := r.FormValue("text")
	if strings.TrimSpace(textVal) != "" {
		ts := uniqueTimestamp(targetDir, now, device, "text.txt")
		filename := fmt.Sprintf("%d_%s_text.txt", ts, device)
		filePath := filepath.Join(targetDir, filename)

		if _, err := writeIntoStore(filePath, strings.NewReader(textVal)); err != nil {
			http.Error(w, "Failed to write text file", http.StatusInternalServerError)
			return
		}
		createdID = filename
		if channel != "" {
			createdID = channel + "/" + createdID
		}
		pushSize = int64(len(textVal))
	}

	// 2. Check for file push
	file, header, err := r.FormFile("file")
	if err == nil {
		defer file.Close()

		// Sanitize filename to avoid path injection
		origFilename := sanitizeFilename(header.Filename)

		ts := uniqueTimestamp(targetDir, now, device, origFilename)
		filename := fmt.Sprintf("%d_%s_%s", ts, device, origFilename)
		filePath := filepath.Join(targetDir, filename)

		n, err := writeIntoStore(filePath, file)
		if err != nil {
			http.Error(w, "Failed to save file data", http.StatusInternalServerError)
			return
		}
		createdID = filename
		if channel != "" {
			createdID = channel + "/" + createdID
		}
		pushSize = n
	}

	if createdID == "" {
		http.Error(w, "Empty push request (no text or file)", http.StatusBadRequest)
		return
	}

	log.Printf("[%s] PUSH SUCCESS: device=%s, id=%s, size=%s", getClientIP(r), device, createdID, formatSize(pushSize))

	// Run rolling deletion to enforce max directory size
	go cleanupOldFiles()
	warmThumb(createdID)

	// Broadcast SSE event
	eventPayload := fmt.Sprintf("data: {\"event\":\"new_msg\",\"channel\":\"%s\",\"id\":\"%s\"}\n\n", channel, createdID)
	broadcaster.Broadcast(channel, eventPayload)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{
		"status": "success",
		"id":     createdID,
	})
}

// handleStream handles SSE long-polling connections.
func handleStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported!", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	channel := strings.TrimSpace(r.URL.Query().Get("channel"))

	client := &SSEClient{
		Channel: channel,
		Message: make(chan string, 10),
	}
	broadcaster.Register(client)
	defer broadcaster.Unregister(client)

	// Send initial connection success event
	fmt.Fprintf(w, "data: {\"event\":\"connected\"}\n\n")
	flusher.Flush()

	notify := r.Context().Done()
	for {
		select {
		case <-notify:
			return
		case msg := <-client.Message:
			fmt.Fprint(w, msg)
			flusher.Flush()
		}
	}
}

// handleAction processes pin, unpin, or delete on a specific card.
func handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload ActionPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}

	safePath, err := getSafeFilePath(payload.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Ensure the file exists
	if _, err := os.Stat(safePath); os.IsNotExist(err) {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}

	switch payload.Action {
	case "pin":
		filename := filepath.Base(payload.ID)
		if !strings.HasPrefix(filename, "pinned_") {
			newID := "pinned_" + filename
			dirPath := filepath.Dir(payload.ID)
			if dirPath != "." && dirPath != "" && dirPath != string(filepath.Separator) {
				newID = filepath.ToSlash(filepath.Join(dirPath, newID))
			}
			newPath, err := getSafeFilePath(newID)
			if err != nil {
				http.Error(w, "Invalid target ID for pin", http.StatusBadRequest)
				return
			}
			if err := os.Rename(safePath, newPath); err != nil {
				http.Error(w, "Failed to pin file", http.StatusInternalServerError)
				return
			}
		}

	case "unpin":
		filename := filepath.Base(payload.ID)
		if newID, ok := strings.CutPrefix(filename, "pinned_"); ok {
			dirPath := filepath.Dir(payload.ID)
			if dirPath != "." && dirPath != "" && dirPath != string(filepath.Separator) {
				newID = filepath.ToSlash(filepath.Join(dirPath, newID))
			}
			newPath, err := getSafeFilePath(newID)
			if err != nil {
				http.Error(w, "Invalid target ID for unpin", http.StatusBadRequest)
				return
			}
			if err := os.Rename(safePath, newPath); err != nil {
				http.Error(w, "Failed to unpin file", http.StatusInternalServerError)
				return
			}
		}

	case "delete":
		if err := os.Remove(safePath); err != nil {
			http.Error(w, "Failed to delete file", http.StatusInternalServerError)
			return
		}
		removeThumb(payload.ID) // deleting a picture must delete every copy of it

	default:
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}

	log.Printf("[%s] ACTION SUCCESS: action=%s, id=%s", getClientIP(r), payload.Action, payload.ID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

// handleDownload serves physical files to the browser.
func handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	// The id is everything after "/api/download/"
	id := strings.TrimPrefix(r.URL.Path, "/api/download/")
	if id == "" {
		http.Error(w, "Missing file ID", http.StatusBadRequest)
		return
	}

	safePath, err := locateFile(id)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	log.Printf("[%s] DOWNLOAD: id=%s", getClientIP(r), id)

	// Parse out original filename for Content-Disposition header
	msg, err := parseFilename(filepath.Base(id), filepath.Dir(safePath))
	origFilename := filepath.Base(id)
	if err == nil {
		if msg.Type == "text" {
			origFilename = "text.txt"
		} else {
			origFilename = msg.Filename
		}
	}

	// ?download=1 forces attachment (trigger browser save dialog); otherwise inline.
	//
	// SECURITY: everything served from /api/download/ must be forced to
	// application/octet-stream. This route is same-origin with the app, so an
	// uploaded .html/.svg would otherwise execute script *with the app's origin*
	// and could read the auth token out of localStorage. We also attach a
	// sandboxing CSP for the case where a client still renders it inline.
	disposition := "inline"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disposition, origFilename))
	// Enable cache control for immutable files (our filenames contain epoch timestamp, so they are immutable)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")

	http.ServeFile(w, r, safePath)
}

// LoginRequest is the JSON body for POST /api/login.
type LoginRequest struct {
	Password string `json:"password"`
	Key      string `json:"key"`
}

// LoginResponse is the JSON reply for POST /api/login.
type LoginResponse struct {
	Status string `json:"status"`
	Token  string `json:"token,omitempty"`
	Error  string `json:"error,omitempty"`
}

// logLogin writes one line per login attempt, whatever the outcome. The values
// are never logged — only their shape (character vs byte counts, which factor
// matched) plus the user agent, which is what actually identifies a client.
func logLogin(ip, outcome, detail string, r *http.Request) {
	ua := r.Header.Get("User-Agent")
	if len(ua) > 90 {
		ua = ua[:90] + "..."
	}
	log.Printf("[%s] LOGIN %s: %s | ua=%q", ip, strings.ToUpper(outcome), detail, ua)
}

// backoffDelaySec converts a failure count into the exponential wait (capped).
func backoffDelaySec(failCount int) int {
	if failCount <= 0 {
		return 0
	}
	d := 1 << (failCount - 1)
	if d > 60 {
		return 60
	}
	return d
}

// loginBlocked reports the remaining seconds a tracker still gates us for.
func loginBlocked(tracker IPAttempt, now time.Time) int {
	if tracker.FailCount <= 0 {
		return 0
	}
	remaining := time.Duration(backoffDelaySec(tracker.FailCount))*time.Second - now.Sub(tracker.LastTime)
	if remaining > 0 {
		return int(remaining.Seconds()) + 1
	}
	return 0
}

// pruneIPAttempts bounds memory under distributed guessing (rotating IPs).
func pruneIPAttempts(now time.Time) {
	const maxTrackedIPs = 10_000
	if len(ipAttempts) <= maxTrackedIPs {
		return
	}
	for k, v := range ipAttempts {
		if now.Sub(v.LastTime) > 24*time.Hour {
			delete(ipAttempts, k)
		}
	}
}

// handleLogin validates password and key behind exponential backoff applied
// BOTH per source IP and globally: any failed attempt slows every wrong
// attempt down — the lever that still bites against attackers rotating IPs.
// Correct credentials never wait (a matching answer is not a guess being
// rate-limited; delaying it would let an attacker lock the owner out).
func handleLogin(w http.ResponseWriter, r *http.Request) {
	// Every branch below returns a log line. A login endpoint that answers the
	// caller but tells the operator nothing is untraceable in practice — the
	// earlier version logged only 401/200, so a rate-limited or malformed
	// attempt (the two most likely when someone says "it just errors") left no
	// trace at all.
	ip := getClientIP(r)
	if r.Method != http.MethodPost {
		logLogin(ip, "rejected", "method "+r.Method, r)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var req LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		logLogin(ip, "rejected", "malformed JSON body: "+err.Error(), r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(LoginResponse{Status: "error", Error: "Invalid request payload"})
		return
	}

	if strings.TrimSpace(req.Password) == "" || strings.TrimSpace(req.Key) == "" {
		logLogin(ip, "rejected", fmt.Sprintf("empty field: password=%t key=%t", req.Password != "", req.Key != ""), r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(LoginResponse{Status: "error", Error: "Password and URL key cannot be empty"})
		return
	}

	// Two independent factors, deliberately both weak individually so they stay
	// typeable on a fresh device from memory:
	//
	//   dimension 1 = you know the URL shape  (?key=…)
	//   dimension 2 = you know the password
	//
	// An attacker guessing blind must match BOTH, so the search space is the
	// product. The shipped pair is a 5-letter lowercase key plus a 4-digit
	// password: 26^5 x 10^4 ≈ 1.2e11 combinations, which at the effective rate
	// (edge limit 3 req / 10 s ≈ 26k/day) is roughly 6e3 years. Each factor alone
	// is far too weak; together they are not. Note the whole margin depends on
	// that rate limit staying in place — see SECURITY.md.
	//
	// The key is normalised (trim + lowercase) because it is typed by hand on a
	// phone keyboard — being unforgiving about case is a usability bug, not a
	// security feature, and costs no entropy worth counting.
	//
	// Constant-time comparisons: never leak how much of the secret matched.
	passwordOK := subtle.ConstantTimeCompare([]byte(req.Password), []byte(config.Password)) == 1
	keyOK := subtle.ConstantTimeCompare(
		[]byte(strings.ToLower(strings.TrimSpace(req.Key))),
		[]byte(strings.ToLower(strings.TrimSpace(config.LoginKey))),
	) == 1

	now := time.Now()
	if !passwordOK || !keyOK {
		attemptsMu.Lock()
		wait := loginBlocked(globalAttempt, now)
		if ipWait := loginBlocked(ipAttempts[ip], now); ipWait > wait {
			wait = ipWait
		}
		pruneIPAttempts(now)
		if wait > 0 {
			attemptsMu.Unlock()
			// Rate-limited attempts used to leave NO trace, which is precisely
			// the case where someone reports "it just errors" and the operator
			// sees an empty log.
			logLogin(ip, "rate-limited", fmt.Sprintf("wait %ds (ip fails=%d, global fails=%d)", wait, ipAttempts[ip].FailCount, globalAttempt.FailCount), r)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(w).Encode(LoginResponse{
				Status: "error",
				Error:  fmt.Sprintf("尝试次数过多，请等待 %d 秒后重试", wait),
			})
			return
		}
		// Failure: record on both this IP and globally.
		ipAttempt := ipAttempts[ip]
		ipAttempt.FailCount++
		ipAttempt.LastTime = now
		ipAttempts[ip] = ipAttempt
		globalAttempt.FailCount++
		globalAttempt.LastTime = now
		gCount := globalAttempt.FailCount
		attemptsMu.Unlock()

		// Say WHICH factor missed, never the values. Without this, "wrong
		// password" and "wrong key in the URL" are indistinguishable from the
		// client's side, which makes a typo in the ?key= look like a bad password.
		// Lengths only — enough to spot a stray character or a truncated URL.
		logLogin(ip, "failed", fmt.Sprintf(
			"passwordOK=%v keyOK=%v | pw chars=%d bytes=%d, key chars=%d (ip fails=%d, global fails=%d)",
			passwordOK, keyOK,
			utf8.RuneCountInString(req.Password), len(req.Password),
			utf8.RuneCountInString(req.Key),
			ipAttempt.FailCount, gCount), r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(LoginResponse{Status: "error", Error: "密码或 URL 参数错误"})
		return
	}

	// Success: clear this IP's history and release the global brake.
	attemptsMu.Lock()
	delete(ipAttempts, ip)
	globalAttempt = IPAttempt{}
	attemptsMu.Unlock()

	logLogin(ip, "success", "credentials accepted", r)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(LoginResponse{Status: "success", Token: config.Token})
}

// handleChannels lists existing channels (namespaces under ./files) + the default "".
// Mechanism self-description: the pipe can name its own namespaces. No business semantics.
func handleChannels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	chans := []string{""} // default channel
	entries, err := os.ReadDir(filesDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				chans = append(chans, e.Name())
			}
		}
	}
	json.NewEncoder(w).Encode(chans)
}
