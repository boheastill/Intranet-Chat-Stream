#!/usr/bin/env python3
"""The message stream on the smallest supported phone (iPhone SE, 375 px wide).

Pins the behaviour that makes ICS usable there:
  - most of the screen belongs to the messages
  - one tap on a text copies all of it, however long, and says so
  - web addresses are links, and only the address is
  - pictures come as thumbnails; originals are never fetched by the list
  - an unchanged list costs an empty 304, and nothing is redrawn
  - the list never moves while you read; news waits behind the pill
  - a file shows its real name and the text sent with it, in one card
  - times are Beijing time on any device

Runs only against an empty instance; it refuses to touch a stream in use.
"""
import json
import os
import struct
import sys
import time
import urllib.request
import zlib
from playwright.sync_api import sync_playwright

BASE = os.environ.get("ICS_TEST_URL", "http://127.0.0.1:8666")
PW = os.environ.get("ICS_TEST_PASSWORD", "66666666")
KEY = os.environ.get("ICS_TEST_KEY", "vip")

res = []
def ck(name, cond, detail=""):
    res.append((name, bool(cond)))
    print(("  PASS  " if cond else "  FAIL  ") + name + (f"  -> {detail}" if detail != "" and not cond else ""))

def api(path, token=None, body=None, ctype="application/json"):
    req = urllib.request.Request(BASE + path, data=body, headers={"Content-Type": ctype})
    if token:
        req.add_header("X-Auth-Token", token)
    with urllib.request.urlopen(req, timeout=20) as r:
        return json.load(r)

def push(token, text=None, file=None, device="ai"):
    b = "----icsboundary"
    parts = [f'--{b}\r\nContent-Disposition: form-data; name="device"\r\n\r\n{device}\r\n'.encode()]
    if text is not None:
        parts.append(f'--{b}\r\nContent-Disposition: form-data; name="text"\r\n\r\n{text}\r\n'.encode())
    if file:
        parts.append(f'--{b}\r\nContent-Disposition: form-data; name="file"; filename="{file[0]}"\r\n\r\n'.encode() + file[1] + b"\r\n")
    parts.append(f"--{b}--\r\n".encode())
    return api("/api/push", token, b"".join(parts), f"multipart/form-data; boundary={b}")["id"]

def png(w, h):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    row = b"\0" + b"".join(bytes((x * 255 // w, 90, 160)) for x in range(w))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(row * h, 1)) + chunk(b"IEND", b""))

with sync_playwright() as p:
    token = api("/api/login", body=json.dumps({"password": PW, "key": KEY}).encode())["token"]
    if api("/api/list", token):
        # It fills the stream with dozens of messages. Never do that to a real one.
        print("SKIPPED: this suite needs an empty instance, and this one has messages in it")
        sys.exit(0)
    made = []   # everything this suite pushes, so it can clean up after itself
    for i in range(60):
        made.append(push(token, f"filler {i}\nsecond line"))
    long_text = "开头 " + "长" * 3380 + " https://a.example.com/" + "x" * 300 + " " + "长文" * 3000 + " 结尾"
    report = "【日报】\n" + "\n".join(f"{i}. 第{i}项检查通过" for i in range(1, 41))
    ids = {}
    for name, text in {
        "links": "看https://a.example.com/x?y=1这里，备用 www.example.com/b。文档 (https://en.example.org/wiki/Rust_(lang)).",
        "only": "https://github.com/boheastill/Intranet-Chat-Stream",
        "evil": '<img src=x onerror="window.pwned=1"> javascript:alert(1) https://"><script>window.pwned=1</script>',
        "code": "验证码 13800138000",
        "report": report,
        "long": long_text,
    }.items():
        ids[name] = push(token, text)
        made.append(ids[name])
    ids["photo"] = push(token, file=("photo.png", png(1600, 1200)), device="mobile")
    ids["bad"] = push(token, file=("broken.webp", b"not an image" * 200000), device="mobile")
    long_name = "2026年12月 三台手机 sing-box 配置（新加坡优先、备用美国）最终确认版-v3 请用这个.json"
    ids["doc"] = push(token, "装法见 https://a.example.com/setup 第二步", file=(long_name, b"{}"))
    made += [ids["photo"], ids["bad"], ids["doc"]]

    b = p.webkit.launch(headless=True)
    dev = dict(p.devices["iPhone SE (3rd gen)"], viewport={"width": 375, "height": 553})
    ctx = b.new_context(**dev, locale="zh-CN")
    ctx.add_init_script(f"localStorage.setItem('ics_token', {json.dumps(token)})")
    # Record what is copied. Reading the real clipboard back needs a permission
    # prompt in WebKit, so the write itself is what gets checked.
    ctx.add_init_script("""
        window.touchy = [];
        const listen = EventTarget.prototype.addEventListener;
        EventTarget.prototype.addEventListener = function (type, ...rest) {
            const ours = !new Error().stack.includes('HitTargetInterceptor');   // Playwright adds its own
            if (ours && /^(touch|pointer|wheel|mouse)/.test(type)) window.touchy.push(type);
            return listen.call(this, type, ...rest);
        };
        window.copied = [];
        navigator.clipboard.writeText = async t => { window.copied.push(t); };
        navigator.clipboard.write = async items => {
            window.copied.push(await (await items[0].getType('text/plain')).text());
        };
        // Playwright's WebKit reports a 304 as 200, so ask the page itself.
        window.listCodes = [];
        const realFetch = window.fetch;
        window.fetch = async (...args) => {
            const r = await realFetch(...args);
            if (String(args[0]).startsWith('/api/list')) {
                window.listCodes.push(r.status);
                if (window.slowList) await new Promise((resolve, reject) => {
                    setTimeout(resolve, 1500);
                    args[1].signal.addEventListener('abort', () => reject(new DOMException('', 'AbortError')));
                });
            }
            return r;
        };
    """)
    pg = ctx.new_page()
    errs, reqs = [], []
    pg.on("pageerror", lambda e: errs.append(str(e)[:200]))
    pg.on("request", lambda r: reqs.append(r.url))
    pg.goto(BASE, wait_until="load", timeout=30000)
    pg.wait_for_selector(".message-card")
    card = lambda name: pg.locator(".message-card").filter(has=pg.locator(f"xpath=self::*[@data-test='{name}']"))
    def tag_cards():
        pg.evaluate("""ids => { for (const [name, id] of Object.entries(ids)) {
            const c = [...document.querySelectorAll('.message-card')].find(c => c.msg.id === id);
            if (c) c.dataset.test = name; } }""", ids)
    tag_cards()
    copied = lambda: pg.evaluate("() => window.copied.splice(0)")

    print("\n### A. the screen belongs to the messages")
    room = pg.evaluate("""() => innerHeight - document.querySelector('header').offsetHeight
                                 - document.querySelector('.input-panel').offsetHeight""")
    ck("header + composer leave >= 80% to messages", room >= 553 * 0.80, f"{room}px of 553")
    ck("header is one line", pg.evaluate("() => document.querySelector('header').offsetHeight") <= 48)
    ck("no horizontal scrolling", pg.evaluate("() => document.documentElement.scrollWidth") <= 375)
    ck("no web fonts or other third parties", not [u for u in reqs if not u.startswith(BASE)], reqs[:3])

    print("\n### B. one tap copies everything")
    card("code").locator(".bubble-content").tap()
    pg.wait_for_timeout(100)
    ck("short text copied on the first tap", copied() == ["验证码 13800138000"])
    ck("a visible confirmation appears", pg.locator("#toast").is_visible() and "已复制" in pg.inner_text("#toast"))
    ck("digits are not turned into a phone link", "telephone=no" in pg.evaluate(
        "() => document.querySelector('meta[name=format-detection]').content"))
    card("report").locator(".bubble-content").tap()
    pg.wait_for_timeout(100)
    ck("folded text is copied in full", copied() == [report])
    card("long").locator(".bubble-content").tap()
    pg.wait_for_timeout(700)
    got = copied()
    ck("text beyond the 10 KB list limit is copied in full", got == [long_text], [len(x) for x in got])
    # Long-press, copy one word, tap to dismiss the selection: that last tap must
    # not replace the word on the clipboard with the whole message.
    pg.evaluate("""() => { const t = document.querySelector('[data-test=code] .bubble-content').firstChild;
        getSelection().setBaseAndExtent(t, 0, t, 3); }""")
    card("code").locator(".bubble-content").tap()
    pg.wait_for_timeout(100)
    ck("dismissing a selection copies nothing", copied() == [])
    pg.wait_for_timeout(500)
    card("code").locator(".bubble-content").tap()
    pg.wait_for_timeout(100)
    ck("the next tap copies again", copied() == ["验证码 13800138000"])
    ck("an address cut in half is not a link", card("long").locator("a.link").count() == 0)
    # iOS swallows the first tap on anything whose :hover rule reveals a button.
    hover = pg.evaluate("""() => { const bad = [];
        const walk = (rules, guarded) => { for (const r of rules) {
            if (r.cssRules && r.media) walk(r.cssRules, guarded || /hover: ?hover/.test(r.media.mediaText));
            else if (!guarded && /:hover/.test(r.selectorText || '')) bad.push(r.selectorText); } };
        for (const s of document.styleSheets) walk(s.cssRules, false); return bad; }""")
    ck("no :hover rule reaches touch screens", not hover, hover)
    ck("nothing listens to touches, so scrolling never waits for us", not pg.evaluate("() => window.touchy"), pg.evaluate("() => window.touchy"))

    print("\n### C. long messages fold")
    ck("long text starts folded", card("report").locator(".folded").count() == 1)
    ck("short text does not", card("code").locator(".btn-fold").count() == 0)
    card("report").locator(".btn-fold").tap()
    ck("unfolds", card("report").locator(".folded").count() == 0)
    card("report").locator(".btn-fold").tap()
    ck("folds again", card("report").locator(".folded").count() == 1)

    print("\n### D. links")
    hrefs = card("links").evaluate("c => [...c.querySelectorAll('a.link')].map(a => [a.textContent, a.href, a.target, a.rel])")
    ck("addresses end where the sentence goes on", [h[0] for h in hrefs] ==
       ["https://a.example.com/x?y=1", "www.example.com/b", "https://en.example.org/wiki/Rust_(lang)"], hrefs)
    ck("open in a new tab without leaking a referrer", all(h[2] == "_blank" and "noopener" in h[3] and "noreferrer" in h[3] for h in hrefs))
    ck("text around the links is intact", card("links").locator(".bubble-content").inner_text().startswith("看https://a.example.com/x?y=1这里，备用 www"))
    ctx.route("https://github.com/**", lambda r: r.fulfill(status=200, body="ok"))
    with ctx.expect_page() as popup:
        card("only").locator(".bubble-content").tap(position={"x": 8, "y": 8})
    popup.value.wait_for_url("https://github.com/**", timeout=5000)
    ck("a link-only message opens wherever you tap it", True)
    popup.value.close()
    ck("following a link does not copy", copied() == [])
    card("only").locator("[data-act=copy]").tap()
    pg.wait_for_timeout(50)
    ck("its copy button still copies the address", copied() == ["https://github.com/boheastill/Intranet-Chat-Stream"])
    ck("markup in a message stays text", pg.evaluate("() => !window.pwned") and card("evil").locator("img, script").count() == 0)

    print("\n### K. a file and its text are one message")
    doc = card("doc")
    ck("the name is shown as it was sent", doc.locator(".file-name").inner_text() == long_name, doc.locator(".file-name").inner_text())
    ck("all of it is visible", doc.locator(".file-name").evaluate("e => e.scrollWidth <= e.clientWidth && getComputedStyle(e).whiteSpace !== 'nowrap'"))
    ck("the text is in the same card, with its link", doc.locator(".caption a.link").get_attribute("href") == "https://a.example.com/setup")
    doc.locator(".caption").tap(position={"x": 10, "y": 20})     # its first line
    pg.wait_for_timeout(100)
    got = copied()
    ck("tapping the text copies the text", got == ["装法见 https://a.example.com/setup 第二步"], got)
    with pg.expect_download() as dl:
        doc.locator(".file-name").tap(position={"x": 10, "y": 15})
    ck("the file is saved under its real name", dl.value.suggested_filename == long_name, dl.value.suggested_filename)
    with pg.expect_download() as dl:
        doc.locator(".file-row .glyph").tap()
    ck("so does tapping the arrow", dl.value.suggested_filename == long_name)
    ck("a file looks like a file: icon with its type, tinted bar, arrow", doc.locator(".file-icon").inner_text() == "JSON" and
       doc.locator(".file-row").evaluate("e => getComputedStyle(e).backgroundColor") != card("code").locator(".bubble-content").evaluate("e => getComputedStyle(e).backgroundColor"))
    ck("a text has none of that", card("code").locator(".file-icon, .glyph").count() == 0)
    ck("a link-only message has its own arrow", card("only").locator(".glyph").count() == 1)
    sent = int(ids["doc"].split("_")[0])
    ck("times are Beijing time, also on a phone set to New York",
       doc.locator(".bubble-time").inner_text() == time.strftime("%m-%d %H:%M", time.gmtime(sent + 8 * 3600)), doc.locator(".bubble-time").inner_text())

    print("\n### E. older messages load as you scroll")
    n0 = pg.locator(".message-card").count()
    for _ in range(12):
        pg.evaluate("() => window.scrollTo(0, document.documentElement.scrollHeight)")
        pg.wait_for_timeout(120)
    n1 = pg.locator(".message-card").count()
    ck("starts with a page, ends with everything", n0 < len(made) <= n1, f"{n0} -> {n1} of {len(made)}")
    tag_cards()

    print("\n### F. pictures")
    card("photo").scroll_into_view_if_needed()
    pg.wait_for_function("() => { const i = document.querySelector('[data-test=photo] img'); return i && i.naturalWidth; }", timeout=8000)
    size = card("photo").locator("img").evaluate("i => [i.naturalWidth, i.naturalHeight, i.offsetHeight]")
    ck("the list shows a thumbnail", size == [640, 480, 180], size)
    ck("the list never fetches an original", not [u for u in reqs if "/api/download/" in u and ("png" in u or "webp" in u)])
    pg.wait_for_timeout(300)
    ck("no broken picture when there is no preview", card("bad").locator("img").count() == 0 and "broken.webp" in card("bad").inner_text())
    ck("it looks like any other file then", card("bad").locator(".file-icon").is_visible() and not card("photo").locator(".file-icon").is_visible())
    card("photo").locator("img").tap()
    pg.wait_for_function("() => document.getElementById('lightboxImg').naturalWidth === 1600", timeout=8000)
    ck("tapping it shows the original", pg.locator("#lightbox.show").count() == 1)
    pg.locator("#lightbox").tap()
    ck("tapping again closes it", pg.locator("#lightbox.show").count() == 0)

    print("\n### G. nothing changed means nothing happens")
    pg.evaluate("""() => { window.mutations = 0; window.listCodes = [];
        new MutationObserver(m => window.mutations += m.length).observe(document.getElementById('timeline'), {childList: true, subtree: true, attributes: true}); }""")
    pg.wait_for_timeout(6500)
    codes = pg.evaluate("() => window.listCodes")
    ck("polls are answered 304", codes and set(codes) == {304}, codes)
    ck("the list is not touched", pg.evaluate("() => window.mutations") == 0)

    print("\n### H. the list never moves while you read")
    pg.evaluate("() => window.scrollTo(0, 1500)")
    pg.wait_for_timeout(300)
    probe = """() => {
        window.probe = window.probe || [...document.querySelectorAll('.message-card')].find(c => c.getBoundingClientRect().top > 100);
        return window.probe.getBoundingClientRect().top; }"""
    before = pg.evaluate(probe)
    made.append(push(token, "arrived while reading"))
    pg.wait_for_selector("#pill:visible", timeout=8000)
    ck("news is announced", "1" in pg.inner_text("#pill"), pg.inner_text("#pill"))
    ck("the text you were reading did not move", pg.evaluate(probe) == before, f"{before} -> {pg.evaluate(probe)}")
    pg.locator("#pill").tap()
    pg.wait_for_timeout(300)
    ck("the pill takes you to it", pg.evaluate("() => scrollY") == 0 and
       pg.locator(".message-card").first.inner_text().find("arrived while reading") >= 0)
    ck("and goes away", pg.locator("#pill").is_hidden())
    pg.evaluate("() => { window.scrollTo(0, 1500); delete window.probe; }")
    pg.wait_for_timeout(300)
    before = pg.evaluate(probe)
    pg.set_input_files("#fileInput", [{"name": "a.txt", "mimeType": "text/plain", "buffer": b"a"},
                                      {"name": "b.txt", "mimeType": "text/plain", "buffer": b"b"}])
    pg.wait_for_function("() => /2/.test(document.getElementById('pill').textContent)", timeout=8000)
    ck("sending files does not move the page either", pg.evaluate(probe) == before, f"{before} -> {pg.evaluate(probe)}")
    pg.locator("#pill").tap()
    pg.wait_for_timeout(300)
    made += pg.evaluate("() => list.filter(m => /^[ab]\\.txt$/.test(m.filename || '')).map(m => m.id)")
    ck("both files arrived", pg.evaluate("() => list.filter(m => /^[ab]\\.txt$/.test(m.filename || '')).length") == 2)

    print("\n### M. search")
    pg.fill("#search", "第40项 日报")
    ck("finds a message by words in any order, wherever it is", pg.locator(".message-card").count() == 1 and "日报" in pg.inner_text("#timeline"), pg.locator(".message-card").count())
    pg.fill("#search", "最终确认版 JSON")
    ck("finds a file by its name", pg.locator(".message-card .file-name").all_inner_texts() == [long_name])
    pg.fill("#search", "没有这个东西")
    ck("says so when there is nothing", "没有找到" in pg.inner_text("#timeline"))
    pg.fill("#search", "filler")
    pg.wait_for_function("() => document.querySelectorAll('.message-card').length >= 10")
    ck("a long result loads in pages too", pg.evaluate("() => document.querySelectorAll('.message-card').length < 60 || hasMouse"))
    pg.fill("#textInput", "sent while searching")
    pg.locator("#pushForm button[type=submit]").tap()
    pg.wait_for_function("() => document.querySelector('.message-card').innerText.includes('sent while searching')", timeout=8000)
    ck("sending ends the search, so you see what you sent", pg.input_value("#search") == "")
    made.append(pg.evaluate("() => list[0].id"))
    ck("typing does not zoom the page", pg.evaluate("() => parseFloat(getComputedStyle(document.getElementById('search')).fontSize)") >= 16)

    print("\n### N. who sent it")
    name = "一个名字特别特别长的自动备份脚本带着三十多个字看看会不会挤坏"
    for n in (name, "商务"):
        r = urllib.request.Request(BASE + "/api/push", json.dumps({"text": f"署名测试 {n[:2]}", "from": n, "device": "ai"}).encode(),
                                   {"X-Auth-Token": token, "Content-Type": "application/json"})
        made.append(json.load(urllib.request.urlopen(r))["id"])
    pg.wait_for_function("() => document.querySelectorAll('.bubble-from').length >= 2", timeout=9000)
    ck("the name is above the message", pg.locator(".bubble-from").first.inner_text() == "商务")
    ck("a long name does not push the buttons out", pg.evaluate("""() => { const c = document.querySelectorAll('.message-card')[1], m = c.querySelector('.more').getBoundingClientRect();
        const t = c.querySelector('.bubble-time'); return m.right <= innerWidth && t.scrollWidth <= t.clientWidth + 1 && document.documentElement.scrollWidth <= innerWidth }"""))
    pg.fill("#search", "商务")
    ck("search finds the sender", pg.locator(".message-card").count() == 1)
    pg.fill("#search", "")

    print("\n### I. pin and delete")
    pg.evaluate("() => window.scrollTo(0, 0)")
    pg.wait_for_timeout(200)
    first = pg.locator(".message-card").first
    first.locator("[data-act=more]").tap()
    first.locator("[data-act=pin]").tap()
    pg.wait_for_selector(".message-card.pinned")
    ck("pin shows at once", first.locator(".bubble-pinned-tag").count() == 1)
    first.locator("[data-act=more]").tap()
    first.locator("[data-act=pin]").tap()
    pg.wait_for_function("() => !document.querySelector('.message-card.pinned')")
    ck("unpin too", first.locator(".bubble-pinned-tag").count() == 0)
    victim = pg.locator(".message-card").filter(has_text="arrived while reading")
    # Worst moment: a list from before the deletion is still on its way.
    pg.evaluate("""() => { window.slowList = true; window.ghosts = 0; etag = '';
        new MutationObserver(ms => ms.forEach(m => m.addedNodes.forEach(n => { if (/arrived while reading/.test(n.textContent)) window.ghosts++; })))
            .observe(document.getElementById('timeline'), {childList: true});
        fetchList(); }""")
    pg.wait_for_timeout(300)
    pg.once("dialog", lambda d: d.accept())
    victim.locator("[data-act=more]").tap()
    victim.locator("[data-act=delete]").tap()
    pg.wait_for_function("() => !document.getElementById('timeline').innerText.includes('arrived while reading')")
    ck("a deleted message is gone", True)
    pg.evaluate("() => { window.slowList = false; }")
    pg.wait_for_timeout(5000)
    ck("and does not come back, not even for a moment", pg.evaluate("() => window.ghosts") == 0 and
       "arrived while reading" not in pg.inner_text("#timeline"), pg.evaluate("() => window.ghosts"))

    print("\n### L. an upload that is cut off continues in pieces")
    big = os.urandom(6 * 1024 * 1024 + 123)     # seven pieces of 1 MB
    pg.route("**/api/push", lambda r: r.abort())
    pg.set_input_files("#fileInput", [{"name": "大 文件.bin", "mimeType": "application/octet-stream", "buffer": big}])
    pg.wait_for_function("() => list.concat(waiting || []).some(m => m.filename === '大 文件.bin')", timeout=20000)
    pg.unroute("**/api/push")
    made.append(pg.evaluate("() => list.concat(waiting || []).find(m => m.filename === '大 文件.bin').id"))
    with urllib.request.urlopen(urllib.request.Request(BASE + "/api/download/" + made[-1], headers={"X-Auth-Token": token})) as r:
        ck("and arrives complete", r.read() == big)

    print("\n### J. a dropped connection loses nothing")
    pg.route("**/api/push*", lambda r: r.abort())
    pg.on("dialog", lambda d: d.accept())
    pg.fill("#textInput", "do not lose me")
    pg.locator("#pushForm button[type=submit]").tap()
    pg.wait_for_timeout(800)
    ck("an unsent text returns to the box", pg.input_value("#textInput") == "do not lose me", pg.input_value("#textInput"))
    pg.unroute("**/api/push*")
    pg.route("**/api/list*", lambda r: r.abort())
    pg.wait_for_selector("#pill.error:visible", timeout=12000)
    ck("being offline is visible", "重连" in pg.inner_text("#pill"), pg.inner_text("#pill"))
    pg.locator("#pill").tap()
    pg.wait_for_timeout(200)
    ck("retrying by hand keeps the notice until it works", pg.locator("#pill.error").is_visible())
    pg.unroute("**/api/list*")
    pg.wait_for_selector("#pill.error", state="hidden", timeout=8000)
    ck("and clears by itself", True)

    ck("no JS errors", not errs, errs[:5])
    b.close()

    for mid in made:
        try:
            api("/api/action", token, json.dumps({"id": mid, "action": "delete"}).encode())
        except Exception:
            pass

bad = [r[0] for r in res if not r[1]]
print(f"\n{'ALL PASS' if not bad else 'FAILURES: ' + str(bad)}")
sys.exit(1 if bad else 0)
