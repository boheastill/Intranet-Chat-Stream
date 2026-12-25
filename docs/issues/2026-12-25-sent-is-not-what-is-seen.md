# What an agent says it sent is not what the user sees

Status: fixed.

## Report

"The AI tells me it sent a file with a long name. In ICS I see two messages: a
file with a short name, and a separate explanation in Chinese."

## Causes

All three suspects were guilty.

1. **Server.** A push with `text` and `file` was stored as two messages, and the
   answer named only the second. Filenames went through `[^a-zA-Z0-9.-_]`: every
   Chinese character became `_`, and so did `-`, because `.-_` is a range. None
   of the 250 files in the main channel had a Chinese name. A wrong field name,
   a second file, a bad channel and text in the wrong encoding were all answered
   with 201.
2. **MCP server.** It no longer started: `mcp` 2.x renamed what it imports. Before that, `push_file` could not carry a text, so agents had to send two
   messages. Explanations in error answers were thrown away.
3. **Documentation.** The answer to a push did not say what had been stored, and
   nothing on the server said how to send.

## Fix

- One push is one message; the text next to a file is its caption.
- The real name is kept, in any language. The ID stays plain ASCII.
- Anything that would arrive differently is refused with an explanation.
- The answer repeats what was stored. `/static/help.txt` says how to send.

Messages sent before this keep the names they were stored under: the originals
were never saved.

## Found on the way

- `/api/download/` answered `Cache-Control: public`. Cloudflare kept pictures and
  PDFs and served them without a token, also after deletion. Now `private`.
- Chunked uploads failed after the third piece (`xhr.json()` does not exist), so
  files over 90 MB, and retries of dropped uploads over 3 MB, never arrived.
- Two pushes in the same second could overwrite each other, or be listed in the
  wrong order.
- Files with `..` in their name could be stored but not opened or deleted.
- A damaged `config.json` started the server with the token and password that are
  written in this public repository. It now refuses to start.
