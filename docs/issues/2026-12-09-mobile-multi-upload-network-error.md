# Multi-file upload from a phone fails with "network error" on a slow or proxied link

Reported 2026-12-09. Status: fixed in 749c26c (frontend only), in production since 2026-12-25T06:41Z. Not yet confirmed on a phone.

## Symptom

Eight phone photos (2.4–5.4 MB each, about 28 MB in total) were selected at once in the web UI on a phone on mobile data, with a VPN/proxy app (sing-box) running. Every upload failed with the alert "文件投递过程中发生网络错误" (`net_err`).

The same eight photos sent over Wi-Fi a few minutes later all arrived (`PUSH SUCCESS` ×8 in the server log, 22:42:46–22:43:01 UTC).

## What the server saw

For the failed attempts, the server log shows nothing: no `REQ` line, no 4xx/5xx, no auth failure. The requests never reached the backend. They were cut between the phone and the origin (the phone's proxy app, the mobile link, or the Cloudflare edge). The browser reports that as an XHR `error` event with status 0.

## Root cause in our code

Two things in `static/index.html` turned a flaky link into a total failure:

1. **All files were uploaded at the same time.** The `fileInput` `change` handler called `uploadItem()` for every selected file in a plain loop. Eight multi-megabyte POSTs then shared one slow, proxied uplink, so they stalled together, and the shared progress bar was fought over by all of them. The Wi-Fi log is consistent with this: the eight files completed in order of size, about 1–2 s apart.
2. **Files under 90 MB had no retry.** Only the chunked path (above `CHUNK_THRESHOLD`) resumes and retries. The plain single-request path showed `net_err` on the first connection drop and gave up.

The network cause itself (why that proxy/mobile path dropped the requests) is outside ICS and was not diagnosed further.

## Fix

- Selected files are uploaded **one at a time** through a promise queue. Drag-and-drop goes through the same handler.
- `uploadItem()` now returns a promise that settles when its upload is finished.
- On a **connection-level error** (XHR `onerror`, status 0) for a file, the upload is handed to the existing resumable chunked path with **1 MB chunks** (`RETRY_CHUNK_SIZE`). That path retries 3 times with backoff and resumes from the byte count the server reports. HTTP errors (401/413/5xx) are unchanged and still shown immediately.
- `sendChunked()` takes an optional `chunkSize` argument; the default stays at 8 MB.

## Verification done

- Both inline scripts in `static/index.html` parse (Node `vm.Script`).
- No Go code changed. No Go test inspects `index.html`.
- **Not yet verified in a real browser.** To check after deploying:
  1. On the phone, with the proxy app on, pick 8 photos. They should upload one after another, each with its own progress.
  2. Turn on airplane mode in the middle of one upload, then turn it off. That file should continue with "retrying" and arrive once.
  3. The server log should show one `PUSH SUCCESS` per file, with no duplicates.
