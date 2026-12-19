package web

import "embed"

// All dashboard assets are local and work without a cellular connection.
//
//go:embed index.html app.css app.mjs model.mjs allowance.mjs travel.mjs terminal.mjs vendor
var Assets embed.FS
