package web

import "embed"

//go:embed templates/* templates/*/* static/* static/*/*
var Assets embed.FS
