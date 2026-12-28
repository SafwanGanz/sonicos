package static

import "embed"

//go:embed index.html
var IndexHTML []byte

//go:embed console.css
var ConsoleCSS []byte

//go:embed console.js
var ConsoleJS []byte

//go:embed wa.css
var WaCSS []byte

//go:embed wa.js
var WaJS []byte

//go:embed manifest.json
var ManifestJSON []byte

//go:embed sw.js
var ServiceWorkerJS []byte

//go:embed assets
var Assets embed.FS

//go:embed fonts
var Fonts embed.FS
