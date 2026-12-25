# iPhone SE: scrolling freezes, messages get a third of the screen, tapping does not copy

Reported 2026-12-25. Status: fixed, in production since 2026-12-25T07:22Z (63184f4). Not yet confirmed on the phone.

## Symptoms

On an iPhone SE (2nd generation), with about a thousand messages in the default channel:

1. Scrolling a couple of centimetres freezes the page for about a second, then it works again, then it freezes again. Android phones are fine.
2. Only a narrow strip of the screen shows messages. Header and composer take the rest.
3. Tapping a message does not copy it. The copy button is at the far end of the message and often shows up late.
4. Links in messages are plain text.

## Causes

**Freezing.** The page did far more work than the phone could hide:

- All 168 pictures of the channel were loaded as originals as soon as the page opened: about 450 MB to download and several GB of pixels once decoded. Safari on a phone with 3 GB of memory keeps throwing decoded pictures away and decoding them again while scrolling.
- Every message was turned into a card at once (about 23,000 elements), each with its own entry animation.
- Every 3 seconds the whole list (about 360 KB) was downloaded and parsed again. Any new message rebuilt all cards and lost the scroll position.
- Web fonts with hundreds of Chinese subsets, a blurred header and an endless animation added layout and paint work on top.

**Tap to copy.** The buttons appeared through `.message-card:hover`. When a tap makes hidden, clickable content visible, iOS treats that tap as "show the hover state" and does not send the click. WebKit does this in `ContentChangeObserver`. So the first tap on any message was swallowed, on every iPhone. Texts over 10 KB were copied cut off, and the confirmation was at the top of the message, usually off screen.

**Small message area.** At 375×553 px the header took 169 px and the composer 163 px plus margins. The list scrolled inside a fixed frame, so the browser bars never got out of the way.

## Fix

- The list shows thumbnails (`/api/thumb/{id}`). The original is loaded when a picture is tapped.
- Cards are created 10 at a time, three screens ahead, and only cards that changed are touched.
- An unchanged list is answered with an empty `304`.
- New messages wait behind a pill while the reader is further down, so nothing moves under the finger.
- Header and composer are one line each, and the page itself scrolls.
- One tap copies the full text and says so. No `:hover` rule applies to touch screens any more.
- Web addresses are links. Long texts fold.

## Measured

Same synthetic data (1,049 messages, 168 pictures, same sizes as the real channel), WebKit at 375×553, on a Mac:

| | before | after |
|---|---|---|
| message area | 205 px (37 %) | 455 px (82 %) |
| first message visible | 1.3 s | 0.2 s |
| pictures downloaded on opening | 323 MB | 0.1 MB |
| memory | 541 MB | 100 MB |
| page elements | 22,820 | 996 |
| CPU time to scroll 9,000 px | 2.8 s | 0.8 s |

`ops/webkit/07-stream.py` pins the behaviour.

## Not verified here

A Mac is too fast to show the one-second freeze itself, before or after. How scrolling feels on the real phone has to be checked on the phone. The same goes for the position of the composer while the keyboard is open.

## Found along the way

The AI pipeline read every uploaded file and looked for trigger words in it. Random bytes that happened to spell one could crash the service or send the start of the file to the AI provider. Neither shows up in the production log. Only typed messages are read now.
