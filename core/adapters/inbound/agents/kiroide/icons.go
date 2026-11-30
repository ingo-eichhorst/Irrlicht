package kiroide

// Kiro IDE: the Kiro ghost mark (the kiro-cli adapter's outline ghost) set
// solid on a purple rounded tile, so the IDE and the CLI read as one family
// but stay distinguishable side by side in the session list. Solid shapes
// only, because the macOS menu-bar renderer (NSImage(data:)) flattens SVG
// gradients to a single color — the constraint vibe's and junie's icons
// document. The tile reads on both light and dark chrome; the themes differ
// only in the eyes' contrast color.
const iconSVGLight = `<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 100 100">
  <rect x="4" y="4" width="92" height="92" rx="18" fill="#7B3FE4"/>
  <path d="M50 18 C33 18 24 31 24 47 V80 L33 72 L42 80 L50 72 L58 80 L67 72 L76 80 V47 C76 31 67 18 50 18 Z" fill="#FFFFFF"/>
  <circle cx="41" cy="46" r="5" fill="#7B3FE4"/>
  <circle cx="59" cy="46" r="5" fill="#7B3FE4"/>
</svg>`

const iconSVGDark = `<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 100 100">
  <rect x="4" y="4" width="92" height="92" rx="18" fill="#7B3FE4"/>
  <path d="M50 18 C33 18 24 31 24 47 V80 L33 72 L42 80 L50 72 L58 80 L67 72 L76 80 V47 C76 31 67 18 50 18 Z" fill="#F2F2F2"/>
  <circle cx="41" cy="46" r="5" fill="#2A1450"/>
  <circle cx="59" cy="46" r="5" fill="#2A1450"/>
</svg>`
