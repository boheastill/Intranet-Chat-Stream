package bus

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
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
var channelNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Message represents the JSON structure of a file/text bubble in the timeline.
type Message struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Filename string `json:"filename,omitempty"`
	Content  string `json:"content,omitempty"` // the text, or the caption of a file
	// Truncated marks Content as only the first 10 KB; the whole text is at
	// /api/download/{id}. Clients should test this, not the wording of the notice.
	Truncated bool   `json:"truncated,omitempty"`
	Size      string `json:"size,omitempty"`
	Time      string `json:"time"` // UTC, like 2026-12-25T07:22:00Z
	Pinned    bool   `json:"pinned"`
	Device    string `json:"device"`
	From      string `json:"from,omitempty"` // the name the sender gave itself
}

// ActionPayload is the JSON structure for pin/unpin/delete operations.
type ActionPayload struct {
	ID     string `json:"id"`
	Action string `json:"action"` // "pin", "unpin", "delete"
}

// channelDir returns the cleaned channel name and its folder. "" is the main
// channel. A bad name is an error: falling back to the main channel, as this
// used to do, put messages where nobody had asked for them.
func channelDir(name string) (channel, dir string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", filesDir, nil
	}
	// A leading dot is reserved for the server's own folders (.chunks, .meta),
	// and refusing it also refuses "." and "..".
	if !channelNameRe.MatchString(name) || name[0] == '.' {
		return "", "", fmt.Errorf("bad channel name %q: use 1-64 of A-Z a-z 0-9 . _ - and do not start with a dot", name)
	}
	return name, filepath.Join(filesDir, name), nil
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

	msg.Time = time.Unix(ts, 0).UTC().Format(time.RFC3339)

	// Check if there is a device tag
	origName := rest
	if possibleDevice, after, ok := strings.Cut(rest, "_"); ok {
		if possibleDevice == "pc" || possibleDevice == "mobile" || possibleDevice == "ai" || possibleDevice == "web" {
			msg.Device = possibleDevice
			origName = after
		}
	}

	var extra caption
	if data, err := os.ReadFile(metaPath(targetDir, filename)); err == nil {
		json.Unmarshal(data, &extra) // damaged: the message is shown without it
	}
	msg.From = extra.From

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
		if extra.Filename != "" {
			msg.Filename, msg.Content = extra.Filename, extra.Text
		}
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

// writeTemp writes src to a new file and returns its path and size. Messages are
// written here first and then moved into place, so the list, which is polled
// every few seconds, never shows one that is only half there. files/.chunks is
// ignored by the list and the quota.
func writeTemp(src io.Reader) (string, int64, error) {
	if err := os.MkdirAll(chunksRoot(), 0755); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(chunksRoot(), "push-*")
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(tmp, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0644) // CreateTemp makes 0600
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", 0, err
	}
	return tmp.Name(), n, nil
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
		// Captions go when their message goes.
		if strings.Contains(path, ".chunks") || filepath.Base(filepath.Dir(path)) == ".meta" {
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
			removeMeta(filepath.Split(f.path))
			if rel, err := filepath.Rel(filesDir, f.path); err == nil {
				removeThumb(filepath.ToSlash(rel))
			}
			log.Printf("[SYSTEM] CLEANUP: removed oldest unpinned file %s (size: %s)", f.name, formatSize(f.size))
		} else {
			log.Printf("[SYSTEM] CLEANUP WARNING: failed to delete file %s: %v", f.name, err)
		}
	}
}
