# Zero-BS X.com Clone — Pixel-Accurate UI/UX Design Systems Specification

**Owner:** `x-ui-designer` (Principal Product & UI/UX Design Systems Engineer)  
**Target:** 1:1 visual, geometric, typographic, and interaction fidelity with X.com — with every piece of monetization, verification, algorithmic ranking, AI, and bio-link spam surgically removed.

---

## 0. Non-Negotiable Anti-Bloat Invariants (QA Gate)

Every component, route, API response rendered in UI, and state transition MUST enforce:

1. **Zero Badges / Checkmarks:** Never render blue checks, gold checks, gray checks, org square avatars, affiliate badges, or subscriber badges anywhere. Every account is visually equal.
2. **Zero Monetization / AI / Bloat:** Never include Grok, Premium, Verified Orgs, Monetization, Ads/Promoted posts, X Money, Creator Studio, Radar, Analytics, Communities, Jobs, Spaces, or Lists bloat.
3. **Zero Algorithmic Feeds:** No "For You" tab, no engagement-ranked timeline, no "Top" search tab, no "Who to follow" injections inside feeds, no promoted trends. Everything is strictly chronological.
4. **Zero Bio Links / Website Field:** No Website/URL input in Edit Profile or Profile Header. Bio strictly rejects URLs/domains in real time (`"Links are not allowed in bios"`) and bio rendering parses `@mentions` and `#hashtags` ONLY.
5. **Views Are Plain Read-Only Counters:** Clicking or focusing the Views count NEVER opens an analytics/impressions modal. It displays a plain counter with tooltip `"Plain counter · Not used for ranking"`. View tracking uses a batched `IntersectionObserver` (`threshold: 0.5`, flush every `2s` via `POST /api/v1/posts/views`).
6. **Configurable Strict Character Limit:** All composer counter/ring logic reads `max_post_chars` from `GET /api/v1/config` (**default: `256` graphemes** via `Intl.Segmenter`, also cleanly supports `512` with zero UI code changes).
7. **100% Self-Hosted / Zero External Services (Prime Directive #5):**
   - Zero external font fetches (pure local system UI font stack).
   - Zero external CDNs, icon kits, or remote emoji sprite sheets (all icons are crisp local inline SVGs; emoji picker uses a bundled local Unicode emoji JSON dataset).
   - Zero external avatar or media URLs (local `/media/*` serving + deterministic local SVG/initials fallback avatars when `avatar_url` is null).
   - Virtualized feeds (`@tanstack/react-virtual`) + normalized Zustand entity store (`entities.posts`, `entities.users`) for 60fps scrolling across thousands of posts.

---

## 1. Visual Design Tokens (Copy-Paste CSS)

Apply `data-theme="lights-out" | "dim" | "light"` and `data-accent="blue" | "yellow" | "pink" | "purple" | "orange" | "green"` on `<html>`. Default is `data-theme="lights-out"` and `data-accent="blue"`. Include an inline `<head>` script to hydrate `localStorage` preferences before first paint (zero FOUC).

```css
:root,
[data-theme="lights-out"] {
  --bg-primary: #000000;
  --bg-secondary: #16181C;
  --bg-tertiary: #202327;
  --bg-elevated: #000000;
  --bg-sticky-header: rgba(0, 0, 0, 0.65);
  --bg-backdrop: rgba(91, 112, 131, 0.4);
  --bg-hover: rgba(231, 233, 234, 0.1);
  --bg-post-hover: rgba(255, 255, 255, 0.03);
  --bg-unread: rgba(29, 155, 240, 0.06);

  --text-primary: #E7E9EA;
  --text-secondary: #71767B;
  --border-primary: #2F3336;
  --border-subtle: #536471;
  --thread-line: #333639;

  --btn-inverted-bg: #EFF3F4;
  --btn-inverted-hover: #D7DBDC;
  --btn-inverted-text: #0F1419;

  --shadow-popover: 0 0 15px rgba(255, 255, 255, 0.2), 0 0 3px 1px rgba(255, 255, 255, 0.15);
}

[data-theme="dim"] {
  --bg-primary: #15202B;
  --bg-secondary: #1E2732;
  --bg-tertiary: #273340;
  --bg-elevated: #15202B;
  --bg-sticky-header: rgba(21, 32, 43, 0.75);
  --bg-backdrop: rgba(91, 112, 131, 0.4);
  --bg-hover: rgba(247, 249, 249, 0.1);
  --bg-post-hover: rgba(255, 255, 255, 0.03);
  --bg-unread: rgba(29, 155, 240, 0.08);

  --text-primary: #F7F9F9;
  --text-secondary: #8B98A5;
  --border-primary: #38444D;
  --border-subtle: #536471;
  --thread-line: #425364;

  --btn-inverted-bg: #EFF3F4;
  --btn-inverted-hover: #D7DBDC;
  --btn-inverted-text: #0F1419;

  --shadow-popover: 0 0 15px rgba(136, 153, 166, 0.2), 0 0 3px 1px rgba(136, 153, 166, 0.15);
}

[data-theme="light"] {
  --bg-primary: #FFFFFF;
  --bg-secondary: #F7F9F9;
  --bg-tertiary: #EFF3F4;
  --bg-elevated: #FFFFFF;
  --bg-sticky-header: rgba(255, 255, 255, 0.85);
  --bg-backdrop: rgba(0, 0, 0, 0.4);
  --bg-hover: rgba(15, 20, 25, 0.1);
  --bg-post-hover: rgba(0, 0, 0, 0.03);
  --bg-unread: rgba(29, 155, 240, 0.06);

  --text-primary: #0F1419;
  --text-secondary: #536471;
  --border-primary: #EFF3F4;
  --border-subtle: #CFD9DE;
  --thread-line: #CFD9DE;

  --btn-inverted-bg: #0F1419;
  --btn-inverted-hover: #272C30;
  --btn-inverted-text: #FFFFFF;

  --shadow-popover: 0 0 15px rgba(101, 119, 134, 0.2), 0 0 3px 1px rgba(101, 119, 134, 0.15);
}

/* Semantic & Action Tokens (Theme-Invariant) */
:root {
  --accent: #1D9BF0;
  --accent-hover: #1A8CD8;
  --accent-tint: rgba(29, 155, 240, 0.1);
  --accent-text-on: #FFFFFF;

  --like: #F91880;
  --like-tint: rgba(249, 24, 128, 0.1);
  --repost: #00BA7C;
  --repost-tint: rgba(0, 186, 124, 0.1);
  --bookmark: #1D9BF0;
  --bookmark-tint: rgba(29, 155, 240, 0.1);
  --warning: #FFD400;
  --danger: #F4212E;
  --danger-hover: #DC1E29;
  --danger-tint: rgba(244, 33, 46, 0.1);
  --danger-border: rgba(244, 33, 46, 0.4);
  --overflow-bg: rgba(244, 33, 46, 0.35);

  /* Radii */
  --radius-pill: 9999px;
  --radius-card: 16px;
  --radius-menu: 12px;
  --radius-input: 4px;

  /* Typography */
  --font-sans: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  --text-xs: 13px;
  --text-sm: 14px;
  --text-base: 15px;
  --text-md: 17px;
  --text-lg: 20px;
  --text-xl: 23px;
  --text-display: 31px;
}

/* Optional Display Settings Accent Overrides */
[data-accent="yellow"] { --accent: #FFD400; --accent-hover: #E6BF00; --accent-tint: rgba(255, 212, 0, 0.1); --accent-text-on: #0F1419; }
[data-accent="pink"]   { --accent: #F91880; --accent-hover: #E01573; --accent-tint: rgba(249, 24, 128, 0.1); --accent-text-on: #FFFFFF; }
[data-accent="purple"] { --accent: #7856FF; --accent-hover: #6A48F0; --accent-tint: rgba(120, 86, 255, 0.1); --accent-text-on: #FFFFFF; }
[data-accent="orange"] { --accent: #FF7A00; --accent-hover: #E66E00; --accent-tint: rgba(255, 122, 0, 0.1); --accent-text-on: #FFFFFF; }
[data-accent="green"]  { --accent: #00BA7C; --accent-hover: #00A66E; --accent-tint: rgba(0, 186, 124, 0.1); --accent-text-on: #FFFFFF; }
```

### Typography & Metric Precision
- **Tabular numerals:** Apply `font-variant-numeric: tabular-nums` to all action counts, profile follow counts, character ring numbers, and full timestamps.
- **Line heights:**
  - `13px / 16px`: Action bar counts, reposted-by headers, timestamps in metadata, footer text.
  - `14px / 18px`: Follow/Following counts strip, secondary metadata.
  - `15px / 20px`: Feed post body (`400`), display names (`700`), `@handle` (`400`), profile bio (`400`), tabs (`700` active / `500` inactive), dropdown items (`700`).
  - `17px / 24px`: Focused thread detail post body (`400`), primary Compose CTA button (`700`).
  - `20px / 24px`: Sticky page titles (`700`), left nav item labels (`400` inactive / `700` active), profile Display Name (`800`), right-rail widget titles (`800`), composer textarea (`400`).
  - `31px / 36px`: Empty state hero titles (`800`).

### Avatar & Media Dimensions
- Feed / Reply / Composer / Notification / Account Pill Avatar: `40px × 40px`, `border-radius: 9999px`, `object-fit: cover`.
- Quoted Post Inline Avatar: `20px × 20px`.
- Profile Banner: `100%` width, `200px` height (`aspect-ratio: 3 / 1` on mobile), fallback fill `var(--bg-tertiary)`.
- Profile Avatar: `134px × 134px` (`clamp(78px, 24vw, 134px)` on `<500px`), `border: 4px solid var(--bg-primary)`, `margin-top: -67px` (50% overlap onto banner).
- Thread Connector Line: `2px` wide, `background: var(--thread-line)`, centered at `x = 19px` within the `40px` avatar column, extending from `4px` below parent avatar to `4px` above child avatar.

---

## 2. Exact 3-Column Responsive Shell

Centered outer container: `max-width: 1265px; margin: 0 auto; display: flex; justify-content: center; min-height: 100dvh;`.

| Breakpoint | Left Nav | Center Column | Right Rail |
|---|---|---|---|
| **Desktop XL (`>= 1280px`)** | `275px` sticky (`height: 100dvh`, `padding: 0 8px`), full icon + `20px` labels, `233px × 52px` Post pill, full account pill | `600px` fixed (`flex-shrink: 0`), `1px solid var(--border-primary)` left & right borders | `350px` sticky, `margin-left: 30px`, `padding: 4px 0 64px` |
| **Desktop Compact (`1024px – 1279px`)** | `68px` (`88px` outer with padding) sticky icon-only rail, `50px × 50px` circular Post icon button, `40px` avatar bottom trigger | `600px` fixed, `1px` side borders | `290px` (`1024–1099px`) / `350px` (`1100–1279px`), `margin-left: 20px` |
| **Tablet (`688px – 1023px`)** | `68px` sticky icon-only rail | `min(600px, calc(100vw - 68px))`, `1px` side borders | Hidden (`display: none`); Search & Active Tags live in Explore |
| **Mobile (`< 688px`)** | Hidden; replaced by **Fixed Bottom Bar** (`height: 53px + env(safe-area-inset-bottom)`, `border-top: 1px solid var(--border-primary)`, 4 icons: Home, Explore, Notifications, Bookmarks) + **Top Mobile Header** (`53px`: `32px` avatar opens slide-over drawer with Profile, Bookmarks, Display Settings, Sign Out; brand mark centered) + **Compose FAB** (`56px × 56px` `--accent` circle, `right: 20px; bottom: calc(73px + env(safe-area-inset-bottom))`) | `100vw`, no side borders | Hidden |

---

## 3. Navigation & Screen-by-Screen Specifications

### 3.1 Left Navigation Rail
- **Brand Mark (`/` or `/home`):** `50px × 50px` circular hover button (`var(--bg-hover)`), renders `@brand-namer`'s final SVG mark at `28px–30px`.
- **Nav Items** (`height: 50px`, `padding: 12px`, `border-radius: 9999px`, `gap: 20px`, `width: fit-content`, hover `var(--bg-hover)`):
  1. **Home** (`/home`) — `26px` Home icon (outline inactive, filled active; small `7px` `--accent` dot at top-right when unread posts exist).
  2. **Explore** (`/explore`) — `26px` Search magnifier (stroke `2px` inactive, `2.75px` active).
  3. **Notifications** (`/notifications`) — `26px` Bell icon + unread counter badge (`min-width: 18px; height: 18px; padding: 0 5px; font-size: 11px; font-weight: 700; background: var(--accent); color: var(--accent-text-on); border: 1.5px solid var(--bg-primary); border-radius: 9999px; position: absolute; top: -4px; right: -4px`).
  4. **Bookmarks** (`/bookmarks`) — `26px` Bookmark ribbon (outline inactive, filled active).
  5. **Profile** (`/:handle`) — `26px` Person silhouette (outline inactive, filled active).
  6. **Display** (opens Display Settings Modal; plus Settings route `/settings` for Account/Muted/Blocked) — `26px` Sliders/Palette icon.
- **Primary Compose Button:** `margin-top: 12px; height: 52px; width: 233px` (desktop) / `50px × 50px` circle with quill/plus icon (compact). `background: var(--accent); color: var(--accent-text-on); font-size: 17px; font-weight: 700; border-radius: 9999px;` hover `var(--accent-hover)`.
- **Bottom Account Pill:** `margin: 12px 0; padding: 12px; border-radius: 9999px; display: flex; align-items: center; gap: 12px;` hover `var(--bg-hover)`. Left `40px` avatar, center stacked Display Name (`15px 700`, truncate) + `@handle` (`15px 400`, secondary, truncate), right `···` icon.
  - Clicking opens upward popover (`width: 300px`, `border-radius: 16px`, `box-shadow: var(--shadow-popover)`): Quick Switch Demo Accounts (if seeded), Display Settings, Settings (Muted & Blocked), Log out `@handle`.
  - When signed out: Shows compact `"Log in"` + `"Create account"` buttons in sidebar AND a sticky bottom banner (`background: var(--accent)`, white copy + outline `"Log in"` + white `"Sign up"` pills).

### 3.2 Home Timeline (`/home`)
- **Sticky Header:** `height: 53px; position: sticky; top: 0; z-index: 20; background: var(--bg-sticky-header); backdrop-filter: blur(12px); border-bottom: 1px solid var(--border-primary); display: flex;`.
- **Two Equal Tabs (`flex: 1`):**
  - **Following** (default when authenticated & following >= 1 account): Reverse-chronological posts & reposts from followed accounts + self.
  - **Latest** (default when signed out or following 0 accounts): Global reverse-chronological firehose of all public posts.
  - Active indicator: `4px` tall pill (`min-width: 56px; border-radius: 9999px; background: var(--accent)`) anchored to bottom edge of tab.
  - Subtle `12px` chronological badge or tooltip on tab hover: `"Reverse-chronological · Newest first"`.
  - **Zero "For You" tab.**
- **Inline Composer:** Directly below header (`padding: 12px 16px; border-bottom: 1px solid var(--border-primary)`), hidden on mobile `<688px` (mobile uses FAB modal).
- **"Show N new posts" Bar:** Appears at top of feed when new posts arrive (`height: 48px; border-bottom: 1px solid var(--border-primary); color: var(--accent); font-size: 15px;`), clicking prepends posts smoothly without jarring scroll jumps.

### 3.3 Post Composer (Inline, Modal, Reply, Quote)
- **Layout:** Left `40px` avatar (`margin-right: 12px`), right flex column (`flex: 1; min-width: 0`).
- **Reply Context:** Above textarea: `"Replying to @handle"` (`15px`, secondary + `--accent` handle). In Reply Modal, parent post renders above with `2px` vertical thread line connecting parent avatar to composer avatar.
- **Textarea + Overflow Highlight Mirror:**
  - Auto-resizing textarea (`font-size: 20px; line-height: 24px; min-height: 52px` inline / `120px` modal; `max-height: 360px`).
  - Placeholders: `"What is happening?!"` (new post), `"Post your reply"` (reply), `"Add a comment"` (quote).
  - Transparent mirror overlay renders text up to `MAX_POST_LENGTH` invisibly and wraps characters past `MAX_POST_LENGTH` in `<mark style="background: var(--overflow-bg); color: transparent; border-radius: 2px;">` so overflow characters visibly glow red in place.
- **Live SVG Circular Character Counter Ring:**
  - Driven dynamically by `MAX_POST_LENGTH` (default `256`, works identically for `512`).
  - `progress = Math.min(len / MAX_POST_LENGTH, 1)`, `remaining = MAX_POST_LENGTH - len`.
  - `len === 0`: Hidden.
  - `remaining > 20`: `20px × 20px` SVG (`viewBox="0 0 24 24"`, circle `r="10"`, circumference `62.83`, `stroke-width="2"`). Track `var(--border-primary)`, fill arc `var(--accent)`, `transform="rotate(-90 12 12)"`.
  - `1 <= remaining <= 20`: Smoothly transitions (`150ms ease`) to `30px × 30px` (`viewBox="0 0 32 32"`, `r="13"`, `stroke-width="2.2"`), arc `var(--warning)` (`#FFD400`), centered numeric text (`13px`, tabular-nums, `var(--text-secondary)`).
  - `-9 <= remaining <= 0`: `30px × 30px`, arc `var(--danger)` (`#F4212E`), centered numeric text in `var(--danger)` (`0`, `-1`..`-9`).
  - `remaining <= -10`: Ring hides; bold `13px` tabular-nums negative counter (`-10`, `-42`) renders in `var(--danger)`.
- **Media Attachments (Up to 4 Images):**
  - Supports file picker, drag-and-drop onto composer, and clipboard paste (`Cmd/Ctrl+V`). Formats: JPEG, PNG, GIF, WebP.
  - Uses exact 1/2/3/4 media grid preview (`border-radius: 16px`, `margin-top: 12px`).
  - Each tile has: top-right `30px × 30px` dark translucent `×` remove button (`rgba(15, 20, 25, 0.75)`), bottom-left `ALT` button (`+ ALT` or `ALT ✓` when filled, opens Alt Text dialog up to `1000 chars`).
- **Emoji Picker:** `320px × 360px` popover (`border-radius: 16px; box-shadow: var(--shadow-popover)`), search box + 8 category tabs, inserts emoji at active caret range.
- **Quoted Post Card:** Embedded `16px` rounded preview card below textarea when quoting.
- **Bottom Action Row:** (`padding-top: 12px; border-top: 1px solid var(--border-primary); display: flex; justify-content: space-between; align-items: center`).
  - Left: Media icon button (disabled at 4 images), Emoji icon button (`34px × 34px` circle, `20px` icon in `var(--accent)`, hover `var(--accent-tint)`).
  - Right: SVG Char Ring + `1px × 24px` divider (`var(--border-primary)`) + `"Post"` / `"Reply"` pill (`height: 36px; padding: 0 16px; font-size: 15px; font-weight: 700; background: var(--accent); color: var(--accent-text-on);`). Disabled (`opacity: 0.5; pointer-events: none`) when empty (no text, no media, no quote), `remaining < 0`, or submitting. Supports `Cmd/Ctrl + Enter`.

### 3.4 Post Card (Feed Item)
- **Container:** `padding: 12px 16px; border-bottom: 1px solid var(--border-primary); transition: background 150ms ease; cursor: pointer;`. Hover: `var(--bg-post-hover)`. Keyboard-selected (`j`/`k`): `box-shadow: inset 3px 0 0 var(--accent); background: var(--bg-post-hover);`.
- **Repost Header (optional):** `margin-bottom: 4px; padding-left: 36px; display: flex; align-items: center; gap: 10px; font-size: 13px; font-weight: 700; color: var(--text-secondary);`. `14px` repost icon + `"{Display Name} reposted"`.
- **Main Row:** `display: flex; gap: 12px;`.
  - Left column (`40px` fixed): `40px` avatar (hover dim overlay) + optional `2px` thread connector line below if connected to next card.
  - Right column (`flex: 1; min-width: 0`):
    - **Author Header:** Display Name (`15px 700`, `var(--text-primary)`, hover underline, truncate) + **NO BADGES** + `@handle` (`15px 400`, secondary, truncate) + `·` + Relative Timestamp (`now`, `12s`, `4m`, `3h`, `Dec 20`, `Dec 20, 2025`; hover underline; tooltip shows exact `"3:42 PM · Dec 23, 2026"`; clicking navigates to permalink) + right-aligned `···` overflow menu (`34px` circle: Delete if author, Copy link, Mute `@handle`, Block `@handle`).
    - **Reply-To Line (optional):** `"Replying to "` (secondary) + `@handle` (`var(--accent)`).
    - **Body Text:** `15px / 20px; white-space: pre-wrap; word-break: break-word; color: var(--text-primary);`.
      - Rich tokenizer: `@[a-zA-Z0-9_]{1,15}` → profile link (`var(--accent)`), `#[a-zA-Z0-9_]+` → `/explore?q=%23tag` (`var(--accent)`), `https?://[^\s]+` → external link (`target="_blank" rel="noopener noreferrer"`, display strips `https?://` and truncates at 30 chars with `…`).
    - **Media Grid (1/2/3/4 images):** `margin-top: 12px; border-radius: 16px; overflow: hidden; border: 1px solid var(--border-primary);`:
      - 1 image: natural aspect clamped to `min-height: 200px; max-height: 510px; width: 100%; object-fit: cover;`.
      - 2 images: `grid-template-columns: 1fr 1fr; gap: 2px; aspect-ratio: 16 / 9;`.
      - 3 images: `grid-template-columns: 1fr 1fr; grid-template-rows: 1fr 1fr; gap: 2px; aspect-ratio: 16 / 9;` with image 1 spanning `grid-row: 1 / 3`.
      - 4 images: `grid-template-columns: 1fr 1fr; grid-template-rows: 1fr 1fr; gap: 2px; aspect-ratio: 16 / 9;`.
      - `ALT` pill badge bottom-left (`rgba(0,0,0,0.77)`, `11px 700`, `2px 6px`, `4px` radius) opens alt text popover. Clicking image opens **Full-Screen Lightbox** (`rgba(0,0,0,0.9)` scrim, `ArrowLeft`/`ArrowRight` navigation, `Escape` close, bottom alt caption).
    - **Quoted Post Card (optional):** `margin-top: 12px; border: 1px solid var(--border-primary); border-radius: 16px; padding: 12px;` (`20px` avatar + Name + `@handle` + `·` + relative time + body + compact media; unavailable post renders `"This post is unavailable."`).
    - **Action Bar:** `margin-top: 12px; margin-left: -8px; display: flex; justify-content: space-between; align-items: center; color: var(--text-secondary);`:
      1. **Reply:** Bubble icon (`18.75px` inside `34px` hover circle) + count (`13px` tabular, omitted if `0`). Hover `--accent` / `--accent-tint`.
      2. **Repost / Quote:** Repost icon + count. Active `--repost` (`#00BA7C`). Click opens 2-item popover: `Repost` / `Undo repost` and `Quote`.
      3. **Like:** Heart icon + count. Active `--like` (`#F91880`). Click triggers 300ms spring scale pop (`0.8 -> 1.25 -> 1.0`) + subtle burst ring (disabled under `prefers-reduced-motion`).
      4. **Views (Plain Read-Only Counter):** 3-bar chart icon (`18.75px`) + plain count. **Strictly non-navigating & non-modal** (`role="status"`, `title` & custom tooltip `"Plain counter · Not used for ranking"`).
      5. **Bookmark + Share (Right Cluster, `gap: 4px`):**
         - **Bookmark:** Ribbon outline → filled (`--bookmark` `#1D9BF0`) + count (hidden when `0`). Toast on toggle.
         - **Share:** Upload/share icon. Click copies canonical URL + toast `"Copied to clipboard"`.

### 3.5 Post Thread / Detail View (`/:handle/status/:id`)
- **Sticky Header:** `height: 53px`, Back arrow button (`34px` circle) + `"Post"` (`20px 700`).
- **Parent Chain:** Rendered above focal post as feed cards with continuous `2px` vertical connector lines between avatars down into the focal post. Scroll automatically aligns focal post cleanly below the sticky header.
- **Focused Main Post (`padding: 12px 16px`):**
  - Header: `40px` avatar + stacked Display Name (`15px 700`, NO badges) & `@handle` (`15px 400`, secondary) + right `···` menu.
  - Body: `17px / 24px` (`margin-top: 12px`).
  - Media Grid / Quoted Post (`margin-top: 12px`).
  - Full Exact Timestamp Row (`padding: 16px 0; border-bottom: 1px solid var(--border-primary); font-size: 15px; color: var(--text-secondary)`):
    - `3:42 PM · Dec 23, 2026` · **`1,420`** `Views` (tooltip `"Plain counter · Not used for ranking"`).
  - **Plain Horizontal Counter Strip** (`padding: 14px 0; border-bottom: 1px solid var(--border-primary); display: flex; flex-wrap: wrap; gap: 20px; font-size: 14px;`):
    - **`42`** `Reposts` · **`7`** `Quotes` · **`318`** `Likes` · **`19`** `Bookmarks` · **`1,420`** `Views` (bold `var(--text-primary)` tabular number + `var(--text-secondary)` label; Views is read-only plain text).
  - **Full-Width Icon Action Bar** (`height: 48px; border-bottom: 1px solid var(--border-primary); display: flex; justify-content: space-around; align-items: center;`): Reply, Repost/Quote, Like, Bookmark, Share (`22px` icons).
- **Inline Reply Composer:** Collapsed single-row `"Post your reply"` with `40px` avatar; expands on focus into full composer (`"Replying to @handle"`).
- **Chronological Replies:** Strictly chronological (oldest-first for coherent thread reading, zero algorithmic sorting), with vertical connector lines when OP continues a sub-thread.

### 3.6 Profile Page (`/:handle`)
- **Sticky Header (`53px`):** Back arrow + Display Name (`20px 700`) stacked over `"{N} posts"` (`13px`, secondary).
- **Banner:** `200px` height (`3:1` mobile), `var(--bg-tertiary)` fallback, clickable lightbox if image exists.
- **Avatar + Action Row (`padding: 12px 16px 0`):**
  - `134px × 134px` avatar (`margin-top: -67px; border: 4px solid var(--bg-primary)`), clickable lightbox.
  - Right controls:
    - Own profile: `"Edit profile"` outlined pill (`height: 36px; border: 1px solid var(--border-subtle); font-weight: 700`).
    - Other user: `···` circle button (`36px`, Mute / Block / Copy profile link) + Follow/Following button:
      - Not following: `"Follow"` solid inverted pill (`--btn-inverted-bg`, `--btn-inverted-text`).
      - Following: `"Following"` outlined pill (`min-width: 104px`); **hover morphs** to `"Unfollow"` (`color: var(--danger); border-color: var(--danger-border); background: var(--danger-tint)`).
      - Blocked: `"Blocked"` solid `--danger` pill (hover `"Unblock"`), profile feed gated behind `"@handle is blocked"`.
- **Bio & Metadata (`padding: 12px 16px`):**
  - Display Name (`20px 800`, NO badges) + `@handle` (`15px`, secondary) + optional `"Follows you"` chip (`11px`, `var(--bg-tertiary)`).
  - **Bio:** `15px / 20px`, parses `@mentions` and `#hashtags` ONLY. **NEVER links.**
  - **Metadata Row (`margin-top: 12px; gap: 12px; font-size: 15px; color: var(--text-secondary)`):** Pin icon + Location (if set) · Calendar icon + `Joined {Month} {Year}`. **NO Website/URL row.**
  - **Follow Counts (`margin-top: 12px; gap: 20px; font-size: 14px`):** **`N`** `Following` · **`N`** `Followers` (clickable to `/:handle/following` & `/:handle/followers`).
- **Tabs (`53px`):** `Posts` | `Replies` | `Media` (3-column square photo grid, `gap: 2px`) | `Likes` — all reverse-chronological.

### 3.7 Edit Profile Modal
- `600px` centered modal (`border-radius: 16px`, full-screen on `<688px`).
- Sticky `53px` header: `×` close + `"Edit profile"` (`20px 700`) + `"Save"` inverted pill.
- Interactive `200px` banner uploader (camera + remove overlays) & `112px` overlapping avatar uploader.
- Outlined floating-label inputs (`border-radius: 4px`):
  - **Name** (`max 50`, required)
  - **Bio** (`max 160`, textarea): Real-time URL/domain validator blocks `https?://`, `ftp://`, `mailto:`, `www.`, bare domains (`example.com`, `linktr.ee/foo`, `x.co/abc`, `foo.io`), and IP URLs:
    ```ts
    export const BIO_URL_REGEX =
      /(?:https?:\/\/|ftp:\/\/|mailto:|www\.|\b[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.(?:com|org|net|io|co|ai|app|dev|xyz|me|gg|tv|so|sh|social|edu|gov|uk|de|jp|ca|fr|au|info|biz|link|page|site|online|tech|blog|news|ly|gl|be|to|cc|vc|fm|us|eu|in|br|nl|se|ch|es|it|gg|substack|linktr|beacons)\b|\b[a-z0-9-]+\.[a-z]{2,}\/)/i;
    ```
    On match: red border (`var(--danger)`), inline `role="alert"` error `"Links are not allowed in bios"`, and `"Save"` disabled. Must also be enforced server-side.
  - **Location** (`max 50`)
  - **Zero Website/URL field.**

### 3.8 Search, Explore & Right Rail
- **Search Input:** Pill (`44px` height, `var(--bg-tertiary)`, focus `var(--bg-primary)` + `1px solid var(--accent)`). Live typeahead dropdown shows recent searches, operator syntax hints (`from:handle`, `#tag`, `"exact phrase"`), and matching accounts.
- **Explore (`/explore` & `/search?q=...`):**
  - Default (no query): `"Active tags"` list (top tags by pure 24h post count, subtitle `"Pure count · No promotion"`) + Global Reverse-Chronological Firehose.
  - With query: Two tabs ONLY — **"Latest"** (strict reverse-chronological matching posts) and **"People"** (matching accounts). Zero "Top" algorithmic tab.
- **Right Rail (`350px`):**
  1. Search Pill (hidden on `/explore` & `/search`).
  2. **Active Tags Card** (`border: 1px solid var(--border-primary); border-radius: 16px`): Top 5 hashtags with raw post counts (`"48 posts"`), subtitle `"Last 24h · Pure count"`.
  3. **Keyboard Shortcuts Card** (`border: 1px solid var(--border-primary); border-radius: 16px`): Compact 6-key cheat sheet + `"All shortcuts (?)"` button.
  4. Minimal footer: `"Chronological · No algorithms · No ads · No bio links"`.

### 3.9 Notifications, Bookmarks, Display Settings & Auth
- **Notifications (`/notifications`):** Sticky header + 2 tabs (`All` | `Mentions`). Reverse-chronological likes (pink heart), reposts (green arrows), follows (blue person), replies/quotes/mentions (inline post card). Unread highlight `var(--bg-unread)`.
- **Bookmarks (`/bookmarks`):** Sticky header + `@handle` + `···` `"Clear all Bookmarks"` (confirm dialog) + reverse-chronological saved posts.
- **Display Settings Modal:** Live sample Post Card preview + 3 Theme Swatches (`Light`, `Dim`, `Lights Out` default) + 6 Accent Color Swatches + Font Size (`Compact 14px` / `Default 15px` / `Large 17px`). Persisted to `localStorage`.
- **Auth Flow:**
  - Visitors can immediately browse the live chronological **Latest** stream in read-only mode (with bottom auth banner). Any mutating action opens the `600px` X-style Auth Modal.
  - **Log In:** Email or `@handle` + Password (show/hide toggle) + optional 1-click `"Demo accounts"` switcher section for instant testing.
  - **Sign Up:** Display Name (`max 50`), `@handle` (`^[a-zA-Z0-9_]{3,30}$` with live validation), Email, Password (`min 8`).

### 3.10 Keyboard Shortcuts (Power-User Parity)
Active globally whenever focus is NOT inside `<input>`, `<textarea>`, `[contenteditable]`, or an open modal (except `Escape` and `Cmd/Ctrl+Enter`):

| Key | Action |
|---|---|
| `j` / `k` | Next / Previous post in feed (smooth scroll + focus bar) |
| `Enter` / `o` | Open focused post thread |
| `l` | Like / Unlike focused post |
| `t` | Repost / Quote focused post |
| `r` | Reply to focused post |
| `b` | Bookmark / Unbookmark focused post |
| `n` | Open Compose Post modal |
| `/` | Focus Search input |
| `g` then `h`/`e`/`n`/`b`/`p` | Navigate to Home / Explore / Notifications / Bookmarks / Profile |
| `.` | Load pending new posts & scroll to top |
| `Escape` | Close modal / popover / lightbox or blur input |
| `?` | Toggle Keyboard Shortcuts Help Modal |
| `Cmd/Ctrl + Enter` | Submit active Post / Reply composer |

### 3.11 Motion, States & Accessibility
- **Optimistic Mutations:** Like, Repost, Bookmark, and Follow update UI immediately with rollback + `--danger` toast on API failure.
- **Skeletons:** Exact `40px` avatar + text-bar shimmers (`var(--bg-tertiary)`) matching Post Card height to prevent CLS.
- **Toasts:** Centered bottom pill (`bottom: 24px` desktop, `72px` mobile), `background: var(--accent)`, white `15px` text, `3s` auto-dismiss, `aria-live="polite"`.
- **Focus & Motion:** `:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }`. Respect `@media (prefers-reduced-motion: reduce)` by disabling heart burst and smooth-scroll animations.
