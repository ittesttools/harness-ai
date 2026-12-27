// Package web contiene l'interfaccia grafica incorporata nel binario.
package web

import "embed"

//go:embed index.html app.js style.css
var FS embed.FS
