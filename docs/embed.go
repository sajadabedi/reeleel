package docs

import _ "embed"

// IconSVG contains the colored Reeleel SVG icon.
//
//go:embed assets/reeleel-icon.svg
var IconSVG []byte

// IconPNG contains the 512x512 square Reeleel PNG icon.
//
//go:embed assets/reeleel-icon.png
var IconPNG []byte
