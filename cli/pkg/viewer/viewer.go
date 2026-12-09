package viewer

import _ "embed"

// Shared open-source frontend assets for Sessions, Runs, Steps, Step Viewer
// (Player, Run Graph, Connection Graph), and the Web Live Widget.
//
// Downstream platforms (such as 23step Cloud) import these assets directly and
// layer commercial/cloud-only UI on top without modifying this package.

//go:embed assets/viewer.css
var CoreCSS []byte

//go:embed assets/step.js
var StepJS []byte

//go:embed assets/runs.js
var RunsJS []byte

//go:embed assets/nav.js
var NavJS []byte

//go:embed assets/inter-latin.woff2
var InterWoff2 []byte

// FaviconPNG is the 32x32 emerald open.23step.com favicon shared by the local
// web UI (`23step serve`) and self-hosted server editions.
//
//go:embed assets/favicon.png
var FaviconPNG []byte

// MarkPNG is the 64x64 emerald open.23step.com brand mark shared by the local
// web UI (`23step serve`) and self-hosted server editions.
//
//go:embed assets/mark.png
var MarkPNG []byte

//go:embed assets/watchtower.css
var WatchtowerCSS []byte

//go:embed assets/watchtower.js
var WatchtowerJS []byte
