# Revive — Brand Brief (v0, locked 2026-12-21)

Status: name, mark, palette and voice are locked. There is no product UI, so the exports wait for a page. Icon artwork is AI-drawn direction; redraw professionally before a public launch.

## Settled decisions
- **Market and language:** developers who run their own apps on their own servers, mostly the owner and coding agents. English.
- **Name:** Revive, after the item that brings a fainted Pokémon back. It names what sets the tool apart: every backup is restored to prove it works. Domain and trademark checks: not done, since it is an internal tool (see open items).
- **Emoji:** ⛑️ a rescue helmet, worn by a small ghost. Why it fits: the ghost is the app that went down, and the helmet is why it came back.
- **Personality:** calm and ready, wrapped in a wink. Serious states (a failed backup, a restore in progress) stay plain; brand moments (the README header, a tested backup) carry the ghost.
- **Theme base:** light.

## Palette
Base colour: `#2EA5FD`, taken from the icon's background. Red started as the base and became the accent when the owner chose the sky background.

| Token | Hex | Role |
| --- | --- | --- |
| Base | `#2EA5FD` | brand moments, large fills, chart fills; text on it is Ink, never white |
| Deep | `#0B63B5` | primary buttons, links, white-text surfaces |
| Ink | `#0A1B2E` | headings, body text, numbers; page background in dark mode |
| Tint | `#E6F4FF` | chips, badges, soft panels |
| Helmet (accent) | `#D9041F` | the one accent: one highlight per page, never an error and never body text |
| Safe | `#13703A` | backup saved and restore tested |
| Alert | `#8A4B00` | failed or overdue. Not red, because red is the helmet |
| Ghost body / blush | `#FDE8E1` / `#FCC9BB` | artwork only |
| Helmet shine | `#EB0F21` | artwork only |

Contrast on light: Ink on white = 17.4:1, Ink on Tint = 15.5:1, Ink on Base = 6.5:1, white on Deep = 6.1:1, Deep on white = 6.1:1, Deep on Tint = 5.4:1, white on Helmet = 5.3:1, Helmet on Tint = 4.7:1, Safe on white = 6.2:1, Safe on Tint = 5.5:1, Alert on white = 6.8:1, Alert on Tint = 6.1:1. On dark: white on Ink = 17.4:1, Base on Ink = 6.5:1. Every pair clears 4.5:1. **White on Base is 2.7:1 and fails: do not use it for text.** Status colours always come with words: `restore tested`, `FAILED`.

## Icon and mascot
- **Mark:** a soft, glossy white ghost with a peach blush, winking and smiling, in a red rescue helmet tilted to its left. Three waves along its lower edge, whole body visible, centred on flat sky blue. Style: Character grid (`styles.md` #1).
- **Files:** `brand/icon-master.png` (master), `brand/revive-icon.png` (512 px with transparent squircle corners, for the README), `brand/variants/` (the four backgrounds, #2 chosen, and the boards of the two earlier rounds), exports in `brand/export/`.
- **Where it appears:** the README header at 160 px and the repo's social preview. **Never:** in a failure email or beside an error, on a red background (the helmet disappears), without the helmet, or beside Pokémon art.
- **No cross on the helmet.** The ⛑️ emoji carries one, but the Red Cross emblem is protected by law. Keep the helmet plain in every redraw.

## Wordmark
`revive.` lowercase, extrabold, tight tracking. Ink on white or Base; white on Ink.

## Typography
No product UI yet; GitHub sets the README in its system stack. For any page: one rounded or geometric sans (Nunito Sans, or the system UI stack) with tabular numbers for sizes, dates and counts, and a monospace for commands and backup names. Required glyphs: `·`, `→`, `✓`, `✗`.

## Layout vibe
Reference: the README headers of bulto, liquida, toro and solarbeam (a centred 160 px icon, the name as a centred h1, one bold promise, a stack line, then a rule). Revive keeps that header. For any future page: a flat Base hero with the ghost large and cropped by the bottom edge, then one row per app on white: name, last tested backup, next one due.

## Copy tone
Readers are developers and coding agents, sometimes on a bad day. Short, plain and exact: say what happened, then what happens next. No jokes when something failed, no exclamation marks.

- Promise: "Backs up every app on your server, and proves each backup restores."
- Success: "bulto: saved, 42 files, restore tested."
- Failure: "bulto: the uploaded backup does not restore. It will try again tomorrow."

## Open items
1. Redraw the mark as a vector before any public launch, which also gives a true SVG favicon.
2. `revive` is also the name of a popular Go linter. Fine for an internal tool; rename or check trademarks before it becomes public.
3. Nothing uses `brand/export/` yet. Wire `web/` in if Revive ever gets a page, and first redraw `icon-maskable-512.png`: a faint square shows where the flat padding meets the icon's gradient.
4. Upload a 1280 × 640 social preview in the repo settings (GitHub has no API for it).
