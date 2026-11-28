// Package export reads live GitHub state (REST GET and read-only GraphQL
// queries) and writes it as config repo YAML, and lists what the contract
// cannot express ("unsupported"). Secret values are never read. The import
// IDs Terraform adopts the live objects with are not written here: `plan`
// resolves them on every run (internal/imports, the same endpoint walk).
package export

// EngineVersion is the engine version written into the $schema headers; the
// CLI sets it from build info ("(devel)" becomes main).
var EngineVersion = "(devel)"
