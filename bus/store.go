package bus

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// maxDirSize is the rolling storage quota for ./files (overridable via env).
var maxDirSize int64 = 2 * 1024 * 1024 * 1024 // 2 GB

// channelNameRe bounds channel names to a safe, non-colliding character set.
// ".chunks" is reserved for in-flight chunked uploads and must stay unreachable.
var channelNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Message represents the JSON structure of a file/text bubble in the timeline.
type Message struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Filename string `json:"filename,omitempty"`
	Content  string `json:"content,omitempty"`
	// Truncated marks Content as only the first 10 KB; the whole text is at
	// /api/download/{id}. Clients should test this, not the wording of the notice.
	Truncated bool   `json:"truncated,omitempty"`
	Size      string `json:"size,omitempty"`
	Time      string `json:"time"`
	Pinned    bool   `json:"pinned"`
	Device    string `json:"device"`
}

// ActionPayload is the JSON structure for pin/unpin/delete operations.
type ActionPayload struct {
	ID     string `json:"id"`
	Action string `json:"action"` // "pin", "unpin", "delete"
}

// getChannelDir extracts the channel query param and returns channel name and safe target directory.
func getChannelDir(r *http.Request) (string, string) {
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	if channel == "" {
		return "", filesDir
	}
	// Whitelist instead of blacklist: deleting characters made distinct inputs
	// collapse onto one directory ("a/b" and "ab" both became "ab"), so a typo
	// could silently read someone else's channel. Reject anything unexpected.
	// The character whitelist alone still admits ".." and ".", which filepath.Join
	// would resolve outside files/ — reject any name made only of dots too.
	if !channelNameRe.MatchString(channel) || strings.Trim(channel, ".") == "" || channel == ".chunks" {
		return "", filesDir
	}
	return channel, filepath.Join(filesDir, channel)
}

// getSafeFilePath validates and returns a clean, safe path to a file inside files/.
func getSafeFilePath(id string) (string, error) {
	// Prevent path traversal
	if strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid file ID")
	}

	safePath := filepath.Clean(filepath.Join(filesDir, id))
	absFilesDir, err := filepath.Abs(filesDir)
	if err != nil {
		return "", err
	}
	absSafePath, err := filepath.Abs(safePath)
	if err != nil {
		return "", err
	}

	if absSafePath != absFilesDir && !strings.HasPrefix(absSafePath, absFilesDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("path traversal detected")
	}

	return safePath, nil
}

// unpinnedID returns the part of a message ID that never changes: pinning
// renames the file by putting "pinned_" in front of its name.
func unpinnedID(id string) string {
	dir, name := path.Split(id)
	return dir + strings.TrimPrefix(name, "pinned_")
}

// locateFile finds a message's file by ID. Pinning renames the file, so an ID
// taken before a pin or unpin elsewhere is still honoured for reading: a page
// that is a few seconds out of date must not have dead links.
func locateFile(id string) (string, error) {
	path, err := getSafeFilePath(id)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	dir, name := filepath.Split(path)
	twin, wasPinned := strings.CutPrefix(name, "pinned_")
	if !wasPinned {
		twin = "pinned_" + name
	}
	twin = filepath.Join(dir, twin)
	if _, err := os.Stat(twin); err != nil {
		return "", os.ErrNotExist
	}
	return twin, nil
}

// parseFilename parses metadata out of the actual filesystem filename.
func parseFilename(filename string, targetDir string) (*Message, error) {
	// Standard: [pinned_]?[timestamp]_[device]_[original_name] or legacy: [pinned_]?[timestamp]_[original_name]
	msg := &Message{
		ID:     filename,
		Device: "pc", // default
	}

	workingName := filename
	if strings.HasPrefix(workingName, "pinned_") {
		msg.Pinned = true
		workingName = strings.TrimPrefix(workingName, "pinned_")
	}

	// Split by first underscore to get timestamp
	tsStr, rest, ok := strings.Cut(workingName, "_")
	if !ok {
		return nil, fmt.Errorf("invalid filename pattern")
	}

	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("failed to parse timestamp")
	}

	msg.Time = time.Unix(ts, 0).Format("2006-01-02 15:04:05")

	// Check if there is a device tag
	origName := rest
	if possibleDevice, after, ok := strings.Cut(rest, "_"); ok {
		if possibleDevice == "pc" || possibleDevice == "mobile" || possibleDevice == "ai" || possibleDevice == "web" {
			msg.Device = possibleDevice
			origName = after
		}
	}

	if origName == "text.txt" {
		msg.Type = "text"
		filePath := filepath.Join(targetDir, filename)
		info, err := os.Stat(filePath)
		if err != nil {
			msg.Content = "[Error: failed to read text message info]"
		} else {
			fileSize := info.Size()
			const limit = 10 * 1024 // 10 KB
			if fileSize <= limit {
				contentBytes, err := os.ReadFile(filePath)
				if err != nil {
					msg.Content = "[Error: failed to read text message]"
				} else {
					msg.Content = string(contentBytes)
				}
			} else {
				f, err := os.Open(filePath)
				if err != nil {
					msg.Content = "[Error: failed to open text message]"
				} else {
					defer f.Close()
					buf := make([]byte, limit)
					n, err := f.Read(buf)
					if err != nil && err != io.EOF {
						msg.Content = "[Error: failed to read partial text message]"
					} else {
						// The cut can land inside a multi-byte character; drop that
						// partial character instead of showing a replacement glyph.
						for i := 0; i < utf8.UTFMax-1 && n > 0; i++ {
							if r, size := utf8.DecodeLastRune(buf[:n]); r != utf8.RuneError || size != 1 {
								break
							}
							n--
						}
						msg.Content = string(buf[:n]) + "\n... [truncated — download the full file to read everything]"
						msg.Truncated = true
					}
				}
			}
		}
	} else {
		msg.Type = "file"
		msg.Filename = origName
		// Get size
		filePath := filepath.Join(targetDir, filename)
		info, err := os.Stat(filePath)
		if err == nil {
			msg.Size = formatSize(info.Size())
		} else {
			msg.Size = "Unknown Size"
		}
	}

	return msg, nil
}

// uniqueTimestamp returns the smallest timestamp >= start for which
// "<ts>_<device>_<suffix>" does not yet exist in dir. Filenames are keyed by
// second, so two same-second pushes would otherwise overwrite each other and
// silently lose a message; nudging the timestamp forward keeps each push distinct.
func uniqueTimestamp(dir string, start int64, device, suffix string) int64 {
	ts := start
	for {
		name := fmt.Sprintf("%d_%s_%s", ts, device, suffix)
		if _, err := os.Stat(filepath.Join(dir, name)); os.IsNotExist(err) {
			return ts
		}
		ts++
	}
}

// writeIntoStore writes src to dst so that dst only ever appears complete. The
// list is polled every few seconds: a client that caught a file halfway through
// being written would show (and, for images, cache) a broken message. The temp
// file sits in files/.chunks, which the list and the quota both ignore.
func writeIntoStore(dst string, src io.Reader) (int64, error) {
	if err := os.MkdirAll(chunksRoot(), 0755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(chunksRoot(), "push-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	n, err := io.Copy(tmp, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0644) // CreateTemp makes 0600
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	return n, err
}

func formatSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}

func getTimestampFromID(id string) int64 {
	name := filepath.Base(id)
	name = strings.TrimPrefix(name, "pinned_")
	tsStr, _, ok := strings.Cut(name, "_")
	if !ok {
		return 0
	}
	ts, _ := strconv.ParseInt(tsStr, 10, 64)
	return ts
}

// cleanupOldFiles traverses filesDir and removes oldest unpinned files if total exceeds limit.
func cleanupOldFiles() {
	type fileInfo struct {
		path string
		name string
		size int64
		ts   int64
	}

	var totalSize int64
	unpinnedFiles := make([]fileInfo, 0)

	err := filepath.Walk(filesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		// Chunked-upload temps are managed by their own janitor (sweepStaleChunks);
		// never count or roll-delete files of an upload in progress.
		if strings.Contains(path, ".chunks") {
			return nil
		}
		totalSize += info.Size()
		name := filepath.Base(path)
		if !strings.HasPrefix(name, "pinned_") {
			ts := getTimestampFromID(name)
			unpinnedFiles = append(unpinnedFiles, fileInfo{
				path: path,
				name: name,
				size: info.Size(),
				ts:   ts,
			})
		}
		return nil
	})

	if err != nil {
		log.Printf("Cleanup warning: failed to walk files directory: %v", err)
	}

	log.Printf("Current Storage Size: %s / Max quota: %s", formatSize(totalSize), formatSize(maxDirSize))

	if totalSize <= maxDirSize {
		return
	}

	// Sort unpinned files by timestamp ascending (oldest first)
	sort.Slice(unpinnedFiles, func(i, j int) bool {
		return unpinnedFiles[i].ts < unpinnedFiles[j].ts
	})

	for _, f := range unpinnedFiles {
		if totalSize <= maxDirSize {
			break
		}

		if err := os.Remove(f.path); err == nil {
			totalSize -= f.size
			if rel, err := filepath.Rel(filesDir, f.path); err == nil {
				removeThumb(filepath.ToSlash(rel))
			}
			log.Printf("[SYSTEM] CLEANUP: removed oldest unpinned file %s (size: %s)", f.name, formatSize(f.size))
		} else {
			log.Printf("[SYSTEM] CLEANUP WARNING: failed to delete file %s: %v", f.name, err)
		}
	}
}
