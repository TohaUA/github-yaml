// Package export reads live GitHub state (REST GET and read-only GraphQL
// queries) and writes it as config repo YAML plus the import map Terraform
// adopts it with, and lists what the contract cannot express
// ("unsupported"). Secret values are never read.
package export

// EngineVersion is the engine version written into the $schema headers; the
// CLI sets it from build info ("(devel)" becomes main).
var EngineVersion = "(devel)"
