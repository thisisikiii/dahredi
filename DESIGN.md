---
name: Dahredi
description: Hub console for NFS storage spread across sites
colors:
  ark: "#0A4D78"
  ark-hover: "#073B5C"
  ark-deep: "#0F293A"
  sky-umi: "#9BD8F4"
  sky-pale: "#E6F5FC"
  canvas-light: "#F4F8FB"
  page-light: "#E7F0F7"
  surface-light: "#FFFFFF"
  line-light: "#DCE6EF"
  muted-light: "#56677B"
  danger-light: "#B42318"
  danger-pale-light: "#FDECEA"
  warn-light: "#9A5B00"
  canvas-dark: "#0A1A26"
  page-dark: "#07141E"
  surface-dark: "#0F2433"
  mist-dark: "#132D40"
  line-dark: "#1F3D53"
  ink-dark: "#E3F1F9"
  muted-dark: "#93ADBF"
  sky-pale-dark: "#123A52"
  sky-line-dark: "#2C6A8F"
  code-bg-dark: "#06111A"
  danger-dark: "#F97970"
  warn-dark: "#F5B451"
  inverse-surface-light: "#0F293A"
  inverse-mist-light: "#163A52"
  inverse-line-light: "#24506D"
  inverse-ink-light: "#E6F5FC"
  inverse-muted-light: "#9DBDD0"
  inverse-surface-dark: "#EEF5FA"
  inverse-mist-dark: "#DDEAF3"
  inverse-line-dark: "#C3D6E4"
  inverse-muted-dark: "#4A6075"
typography:
  title:
    fontFamily: "Plus Jakarta Sans, Inter, system-ui, sans-serif"
    fontSize: "1.25rem"
    fontWeight: 700
    lineHeight: 1.3
    letterSpacing: "-0.01em"
  heading:
    fontFamily: "Plus Jakarta Sans, Inter, system-ui, sans-serif"
    fontSize: "1rem"
    fontWeight: 700
    lineHeight: 1.4
  body:
    fontFamily: "Plus Jakarta Sans, Inter, system-ui, sans-serif"
    fontSize: "14px"
    fontWeight: 400
    lineHeight: 1.5
  label:
    fontFamily: "Plus Jakarta Sans, Inter, system-ui, sans-serif"
    fontSize: "11px"
    fontWeight: 700
    letterSpacing: "0.06em"
  metric:
    fontFamily: "JetBrains Mono, ui-monospace, monospace"
    fontSize: "24px"
    fontWeight: 700
    letterSpacing: "-0.02em"
    fontFeature: "tnum"
  data:
    fontFamily: "JetBrains Mono, ui-monospace, monospace"
    fontSize: "12px"
    fontWeight: 400
    fontFeature: "tnum"
rounded:
  sm: "6px"
  md: "8px"
  lg: "12px"
  xl: "16px"
  pill: "999px"
spacing:
  xs: "4px"
  sm: "8px"
  md: "12px"
  lg: "16px"
  xl: "20px"
  2xl: "24px"
components:
  button-primary:
    backgroundColor: "{colors.ark}"
    textColor: "{colors.surface-light}"
    rounded: "{rounded.md}"
    height: "34px"
    padding: "0 12px"
  button-primary-hover:
    backgroundColor: "{colors.ark-hover}"
  button-primary-dark:
    backgroundColor: "{colors.sky-umi}"
    textColor: "{colors.ark-deep}"
  button-secondary:
    backgroundColor: "{colors.surface-light}"
    textColor: "{colors.ark-deep}"
    rounded: "{rounded.md}"
    height: "34px"
  button-danger:
    backgroundColor: "{colors.surface-light}"
    textColor: "{colors.danger-light}"
    rounded: "{rounded.md}"
  card:
    backgroundColor: "{colors.surface-light}"
    rounded: "{rounded.lg}"
    padding: "20px"
  card-dark:
    backgroundColor: "{colors.surface-dark}"
  chip:
    backgroundColor: "{colors.sky-pale}"
    textColor: "{colors.ark}"
    rounded: "{rounded.sm}"
    padding: "2px 8px"
  input:
    backgroundColor: "{colors.canvas-light}"
    textColor: "{colors.ark-deep}"
    rounded: "{rounded.md}"
    height: "36px"
  code-block:
    backgroundColor: "{colors.ark-deep}"
    textColor: "{colors.sky-pale}"
    rounded: "{rounded.lg}"
  nav-item-active:
    backgroundColor: "#17435F"
    textColor: "{colors.sky-umi}"
    rounded: "{rounded.md}"
    height: "40px"
  sidebar:
    backgroundColor: "{colors.inverse-surface-light}"
    textColor: "{colors.inverse-ink-light}"
  sidebar-dark:
    backgroundColor: "{colors.inverse-surface-dark}"
    textColor: "{colors.ark-deep}"
  editor:
    backgroundColor: "{colors.inverse-surface-light}"
    textColor: "{colors.inverse-ink-light}"
    rounded: "{rounded.lg}"
  editor-dark:
    backgroundColor: "{colors.inverse-surface-dark}"
    textColor: "{colors.ark-deep}"
---

# Design System: Dahredi

## Overview

**Creative North Star: "The Harbor Chart"**

Dahredi's console reads like a harbor master's chart: calm water, crisp lines, every vessel accounted for. The Umi palette comes from the reference mock (`dahredi_nfsv4_2_storage_fabric.html`, kept outside the repo) and from the wave mark: deep Ark navy for authority, Sky Umi blue for the sea, and a faint seigaiha (concentric wave) pattern on the canvas behind the cards. Cards sit flat on that water with 1px borders and no drop shadows.

This is an Operate surface. An admin opens it to see which nodes answer, how full they are, whether replicas are in sync, and to create, mount, sync, promote or delete shares. Scanability wins over expression. The brand shows up in the wave mark, the seigaiha canvas, the hero wave illustration on the overview, and in the discipline of one accent colour.

Light and dark themes share every token name. The toggle sits in the top bar (and on the sign-in page), the choice lives in `localStorage["dahredi.theme"]`, and the first visit follows `prefers-color-scheme`. An inline script in `<head>` sets `data-theme` on `<html>` before first paint, so the page never flashes the wrong theme.

**Key Characteristics:**
- Flat, bordered cards on a patterned canvas; depth comes from tone, not shadow.
- Two tones: the navigation, the hero, the file editor and other framing surfaces take the opposite theme's colours, so every screen has a dark and a light layer.
- One accent (Ark in light, Sky Umi in dark) for primary actions, current selection and healthy state.
- Red only for failure: offline nodes, failed syncs, destructive actions.
- Monospace for data only: names of shares, paths, addresses, sizes, counts, commands.
- Real data everywhere. No sparklines or charts standing in for numbers the hub does not measure.

## Colors

A navy-and-sea palette: one saturated blue does all the work, neutrals carry a cool blue cast.

### Primary
- **Ark Navy** (#0A4D78): primary buttons, active nav, links, accent text, healthy status dots and meters in light theme. Hover deepens to **Ark Hover** (#073B5C).
- **Sky Umi** (#9BD8F4): the sea. Wave illustration, chip borders, selection highlight. In dark theme it becomes the accent and the primary button fill, with Ark Deep text on it.

### Neutral (light)
- **Ark Deep** (#0F293A): body text and code-block background.
- **Page** (#E7F0F7), **Canvas** (#F4F8FB, with the seigaiha pattern), **Surface** (#FFFFFF): page, workspace, cards.
- **Line** (#DCE6EF): every border and divider.
- **Muted** (#56677B): secondary text. Passes 4.5:1 on Surface and Canvas.
- **Sky Pale** (#E6F5FC): chip and active-nav fill.

### Neutral (dark)
- **Page** (#07141E), **Canvas** (#0A1A26), **Surface** (#0F2433), **Mist** (#132D40), **Line** (#1F3D53).
- **Ink** (#E3F1F9) text, **Muted** (#93ADBF) secondary text, **Sky Pale dark** (#123A52) chip fill with **Sky Line dark** (#2C6A8F) borders.

### Inverse (two-tone)
A second token set, applied by CSS scope to framing surfaces. It flips with the theme, so those surfaces always contrast with the page.
- **In light theme:** deep Ark panels. Surface #0F293A, Mist #163A52, Line #24506D, Ink #E6F5FC, Muted #9DBDD0, accent and primary Sky Umi (#9BD8F4) with Ark Deep text on primary buttons.
- **In dark theme:** pale mist panels. Surface #EEF5FA, Mist #DDEAF3, Line #C3D6E4, Ink #0F293A, Muted #4A6075, accent and primary Ark (#0A4D78) with white text on primary buttons. Code inside them sits on #F7FAFC.
- **Applied to:** sidebar, tablet rail, mobile tab bar, overview hero, file editor, code blocks, table header rows, dialog headers and toasts. Everything else (top bar, cards, tables, forms) keeps the page theme.

### State
- **Danger** (#B42318 light / #F97970 dark) on **Danger Pale** (#FDECEA / #3A1A1D): offline nodes, failed syncs, delete buttons, capacity over 90%.
- **Warn** (#9A5B00 / #F5B451): tool chips that destroy data (`delete_share`, `delete_file`).

### Named Rules
**The One Accent Rule.** Ark (or Sky Umi in dark) marks what is primary, selected or healthy. Nothing decorative gets the accent except the wave illustration and the brand mark.

**The Two Tones Rule.** Framing and focus surfaces (navigation, the hero, the editor, code, headers of tables and dialogs, toasts) take the inverse tone. Working surfaces (cards, tables, forms) keep the page tone. Add a surface to the inverse list in `style.css` instead of picking colours for it by hand, so both themes stay paired.

**The Red Means Broken Rule.** Red appears only when something failed or a click destroys data. Never for emphasis.

## Typography

**Body Font:** Plus Jakarta Sans (fallback Inter, system-ui)
**Data Font:** JetBrains Mono (fallback ui-monospace), with tabular numerals

**Character:** a friendly geometric sans for interface text, paired with a precise mono that only ever carries data.

### Hierarchy
- **Title** (700, 1.25rem, -0.01em): page titles in each tab card and the host name in the overview hero.
- **Heading** (700, 1rem): card and dialog headings.
- **Body** (400, 14px, 1.5): descriptions and lead text, capped near 70ch.
- **Small** (500 to 600, 12px): buttons, form labels, card descriptions.
- **Label** (700, 11px, uppercase, 0.06em): table headers and the sidebar section labels.
- **Metric** (JetBrains Mono 700, 24px): KPI values.
- **Data** (JetBrains Mono 400 to 600, 11 to 13px): share names, paths, IPs, sizes, mount commands.

### Named Rules
**The Mono Is Data Rule.** If the text is not something you could paste into a terminal or compare as a number, it is not set in mono.

## Layout

Three navigation forms, switched by viewport width with CSS only:
- **Desktop (over 1100px):** 240px sidebar with the brand, nav (Overview, Shares, Storage nodes, MCP) and a fleet-capacity card at the bottom. Tables for shares and nodes.
- **Tablet (768 to 1100px):** 76px icon rail. KPIs in two columns, bento stacks, tables become two-column cards.
- **Mobile (under 768px):** bottom tab bar, 64px tall. One column. The top bar keeps only icon buttons and the status pill.

The workspace has a 64px top bar (status pill, host, Refresh, New share, theme toggle, sign out) and a scrolling main area with 24px padding (16px on mobile). Tab content caps at 1440px. Overview is a hero card, a row of four KPI cards, then a 12-column bento: sites and nodes (8 columns) beside the largest shares (4 columns). Gaps are 16px between cards and 20px between sections.

## Elevation & Depth

Flat. Cards, nav and top bar sit on the canvas with a 1px Line border and no shadow. Depth comes from tone: Canvas below, Surface above, Mist for inset panels (site groups), and the inverse tone for framing surfaces (sidebar, hero, editor, code blocks, table and dialog headers).

### Shadow Vocabulary
- **Overlay** (`0 12px 32px -12px rgba(15,41,58,.28)` light, `0 16px 40px -12px rgba(0,0,0,.6)` dark): dialogs and toasts only, because they float above the page.

## Shapes

Radii: 6px for chips and segmented buttons, 8px for buttons, inputs and nav items, 12px for cards, code blocks and site groups, 16px for dialogs, full round for status pills, dots and meters. Borders are always 1px. Selected rail items get a full 1px accent border, never a one-sided bar.

## Components

- **Buttons:** 34px tall (28px small). Primary is filled accent; secondary is Surface with a Line border; danger is Surface with red text and a pale red border. While a request runs, the button disables and shows a spinning refresh icon with a verb ("Syncing", "Creating").
- **Status pill:** in the top bar, sky when every node answers, red with a count when any node is offline.
- **Chips:** sky for neutral facts and healthy sync ages, plain grey for "1 copy", red for failed sync, amber for destructive MCP tools.
- **Meters:** 6 to 8px rounded bars, accent fill, red above 90% used.
- **Tables:** uppercase 11px headers on an inverse-tone row, 12px by 16px cells, single-line cells, mono sub-lines for paths and sites. Under 1100px every table becomes a card grid with a definition list.
- **Dialogs:** native `<dialog>` with an inverse-tone header, used for New share (with a live mount preview), Mount commands (tabs for Linux, fstab, Docker volume, Compose) and confirmations. Deleting a share requires typing its name.
- **Code blocks:** inverse tone in both themes: dark navy in light theme, pale mist in dark theme, with a Copy button in the header and JetBrains Mono text.
- **File editor:** an inverse-tone card under the file list: a header bar with the path, size and mode plus Wrap, Copy all, Download and Save, over a monospace textarea. Ctrl+S saves; a dot after the path marks unsaved changes.
- **Toasts:** inverse tone, bottom right (above the tab bar on mobile), sky border for success, red for errors. They replace `alert()`.
- **Empty states:** dashed border, one bold line, one line that says what to do, and the button that does it.

## Do's and Don'ts

- Do show only numbers the hub really knows: node capacity, share bytes and files, sync time and result.
- Do keep focus rings visible (2px accent outline, 2px offset) and keep every control a real `<button>`, `<select>` or `<input>`.
- Do respect `prefers-reduced-motion`; motion is limited to a 220ms tab fade, dialog rise and the sync pulse.
- Don't add drop shadows to cards or gradients to text.
- Don't use the accent on inactive or decorative elements.
- Don't set labels or prose in mono.
- Don't load Tailwind or any script from a CDN. The console ships inside the Go binary; only the two Google Fonts load from the web, with system fallbacks.
