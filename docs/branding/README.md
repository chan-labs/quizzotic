# Quizzotic branding (draft)

> **Option D is in use:** the web UI shows its logomark in the page header and its favicon in the browser tab. It follows the Chan Labs brand (Quizzotic is a Chan Labs project). A to C predate that brand and nothing uses them.
>
> The files here are the source. The web UI serves copies from `internal/web/static/brand/`: `logomark.svg` and `logomark-dark.svg` unchanged, and one `favicon.svg` that is option D's `favicon.svg` plus the `favicon-dark.svg` colors under `prefers-color-scheme: dark`. Change a file here first, then update its copy; a test fails if they drift.

Each option contains:

- `logomark.svg` / `logomark-dark.svg`: square icon (64x64 viewBox), legible from 16 px to 512 px. Option D is the exception: its logomark holds only from 32 px up, and its favicon covers 16 to 24 px.
- `logo.svg` / `logo-dark.svg`: mark plus the "Quizzotic" wordmark (260x64 viewBox).

Option D also has `favicon.svg` / `favicon-dark.svg` (64x64 viewBox), a heavier drawing for 16 to 24 px, because the Chan Labs brand gives every mark a separate favicon for those sizes.

The `-dark` files are for dark backgrounds. All files are flat, hand-written SVG with a `viewBox` and a `<title>`, no external fonts or images.

**Wordmark note:** the "Quizzotic" wordmark is outlined: it is a `<path>` of glyph outlines, not live text, so no font needs to be installed to render it. The glyphs are Inter Bold (OFL-licensed) at 38 px with -0.5 letter-spacing and font kerning, stretched to a 176-unit width, positioned at x=80, baseline y=45. Option D differs: its wordmark is IBM Plex Sans Condensed SemiBold (OFL-licensed; the Chan Labs lockup face), set at the size of the mark's letters with font kerning and no stretching; see option D below. To regenerate or change any wordmark, shape the text with HarfBuzz and emit the outlines with fontTools using the static fonts from the official release (rsms/inter for Inter, IBM/plex for IBM Plex Sans Condensed); the font files are not kept in the repository.

## Options

### A. Question loop

A rounded indigo tile with a white question mark whose hook closes into a loop, an amber dot, and a dotted forgetting curve running behind it. Says "quiz" first, "recall over time" second.

Colors: indigo `#4338CA`, white `#FFFFFF`, amber `#FBBF24`, curve `#8B85F0`; wordmark `#1E1B4B`. Dark: tile `#E0E7FF`, mark `#312E81`, dot `#B45309`; wordmark `#E0E7FF`.

### B. Card stack

Three stacked flashcards with a teal check on the front card and an amber spark (the "-otic" quirk). Most literal, most playful; the dark variant swaps to a navy front card.

Colors: ink `#0F172A`, teal `#0F766E` / `#5EEAD4` / `#99F6E4`, spark `#F59E0B`; wordmark `#0F172A`. Dark: ink `#E2E8F0`, front card `#0F172A`, check `#5EEAD4`, spark `#FBBF24`; wordmark `#E2E8F0`.

### B-curve. Card stack with a forgetting-curve easter egg

Option B, unchanged in silhouette, plus a thin forgetting curve (steep exponential decay flattening out, the Ebbinghaus shape) drawn on the front card behind the check. It is a thin (1.2-unit) dotted line in a pale teal, so at 16-32 px it disappears into the card and the mark reads exactly as B; at larger sizes it shows up as a quiet nod to spaced repetition. Same colors as B, with the curve in `#5EEAD4` (light) and `#0F766E` (dark). Files live in `option-b-curve/`.

### C. Review Q

A bold monogram Q in a single color. The tail is an arrow, so the letter itself reads as "go again". Strongest as a favicon and app icon; one color keeps it easiest to reproduce.

Colors: burnt orange `#C2410C`; wordmark `#7C2D12`. Dark: `#FB923C`; wordmark `#FFEDD5`.

### D. Chan Labs project card (recommended)

Built from the Chan Labs marks, so Quizzotic reads as part of that family:

- **Construction:** the 44-unit grid of the Chan Labs mark, scaled to the 64 viewBox. The frame is the notched square that the Chan Labs brand proposes for "a Chan Labs project" (stroke 2.4). Here the notch also reads as the turned corner of a flashcard.
- **Title block:** as in the Chan Labs `CL` mark, letters sit over a rule at y 29.5 (stroke 1.2). The letter is a `Q` in IBM Plex Sans Condensed Bold, outlined, at the cap height of the `CL` letters.
- **Recall:** the cell under the rule holds three ticks whose gaps double (4, 8, then 16 units to the dot), like review intervals that grow each time an answer is recalled. The next review is the accent dot.
- **Dot:** the accent dot (r 4.6) straddles the bottom-right corner, as on every Chan Labs mark.
- **Favicon:** following the Chan Labs favicon, a heavy frame (stroke 4), a bold `Q`, no rule and no ticks, and a larger dot (r 6). Use it from 16 to 24 px; use the logomark from 32 px up.
- **Logo:** the Chan Labs title-block lockup. "Quizzotic" in IBM Plex Sans Condensed SemiBold (one step lighter than the mark's Bold) sits in the upper cell, and the rule continues to the full width.

Colors (Chan Labs tokens): ink `#14213A`, accent `#D4642C`. Dark (Chan Labs blueprint): ink `#E8EEF6`, accent `#F08A54`. The accent is only ever the dot, never text.

## Preview

| Option | Logomark | Logo | Logomark (dark) | Logo (dark) |
| --- | --- | --- | --- | --- |
| A | <img src="option-a/logomark.svg" width="64" alt="Option A logomark"> | <img src="option-a/logo.svg" width="220" alt="Option A logo"> | <img src="option-a/logomark-dark.svg" width="64" alt="Option A logomark, dark"> | <img src="option-a/logo-dark.svg" width="220" alt="Option A logo, dark"> |
| B | <img src="option-b/logomark.svg" width="64" alt="Option B logomark"> | <img src="option-b/logo.svg" width="220" alt="Option B logo"> | <img src="option-b/logomark-dark.svg" width="64" alt="Option B logomark, dark"> | <img src="option-b/logo-dark.svg" width="220" alt="Option B logo, dark"> |
| B-curve | <img src="option-b-curve/logomark.svg" width="64" alt="Option B-curve logomark"> | <img src="option-b-curve/logo.svg" width="220" alt="Option B-curve logo"> | <img src="option-b-curve/logomark-dark.svg" width="64" alt="Option B-curve logomark, dark"> | <img src="option-b-curve/logo-dark.svg" width="220" alt="Option B-curve logo, dark"> |
| C | <img src="option-c/logomark.svg" width="64" alt="Option C logomark"> | <img src="option-c/logo.svg" width="220" alt="Option C logo"> | <img src="option-c/logomark-dark.svg" width="64" alt="Option C logomark, dark"> | <img src="option-c/logo-dark.svg" width="220" alt="Option C logo, dark"> |
| D (recommended) | <img src="option-d/logomark.svg" width="64" alt="Option D logomark"> | <img src="option-d/logo.svg" width="220" alt="Option D logo"> | <img src="option-d/logomark-dark.svg" width="64" alt="Option D logomark, dark"> | <img src="option-d/logo-dark.svg" width="220" alt="Option D logo, dark"> |
| D favicon | <img src="option-d/favicon.svg" width="32" alt="Option D favicon"> | | <img src="option-d/favicon-dark.svg" width="32" alt="Option D favicon, dark"> | |

The dark variants have transparent backgrounds, so on a light page (such as GitHub's light theme) they appear washed out in this table; view them on a dark background.
