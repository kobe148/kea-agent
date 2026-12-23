// Package assets makes the original Kea mascot available to the embedded UI.
package assets

import _ "embed"

//go:embed kea.png
var Logo []byte
