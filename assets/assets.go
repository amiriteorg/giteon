// Package assets holds files that Giteon's pages share with the README and with the forge's look.
package assets

import "embed"

//go:embed icon.svg fonts/*.woff2
var Files embed.FS
