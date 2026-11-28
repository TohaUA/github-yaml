// Package githubyaml embeds the Terraform modules and JSON Schemas shipped
// with the engine so the CLI and its Terraform code version together.
package githubyaml

import "embed"

// FS holds the trees rooted at terraform/ and schema/.
//
//go:embed all:terraform all:schema
var FS embed.FS
