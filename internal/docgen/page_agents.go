package docgen

import "strings"

// checkCommands are the checks CI runs on every pull request in its go and
// terraform jobs (.github/workflows/ci.yml), in the order a contributor runs
// them. They fill the checks GEN block of CONTRIBUTING.md and AGENTS.md.
var checkCommands = []string{
	"go vet ./...",
	"go test ./...",
	"tofu fmt -check -recursive terraform",
}

// neverRules are the engine contributor rails: what an agent or contributor
// working in an engine checkout never does. AGENTS.md owns them (its never
// GEN block); the contributor skills transclude the same block.
var neverRules = []string{
	"Create, move or delete a `v*` tag. Releases are the owner's.",
	"Push a branch or merge a pull request.",
	"Commit owner data: a real login, organization, runner name, host, endpoint, path or secret. Use the synthetic values the fixtures use.",
	"Edit `compat/<v>/` by hand. It changes only through `go test ./internal -run TestCompat -update`, reviewed as data.",
	"Change `ENGINE_VERSION` in `.github/workflows/ghyaml-*.yml` outside a release.",
	"Run a test with `-update` or `-docgen` to turn it green without reading the diff it writes.",
}

func init() {
	registerBlocks(Blocks{Path: "CONTRIBUTING.md", Render: func(string) (map[string]string, error) {
		return map[string]string{"checks": checksBlock()}, nil
	}})
	registerBlocks(Blocks{Path: "AGENTS.md", Render: func(string) (map[string]string, error) {
		return map[string]string{"checks": checksBlock(), "never": neverBlock()}, nil
	}})
}

// checksBlock is the sh fence of checkCommands.
func checksBlock() string {
	return "```sh\n" + strings.Join(checkCommands, "\n") + "\n```\n"
}

// neverBlock is the never GEN block: one bullet per rail.
func neverBlock() string {
	var b strings.Builder
	for _, r := range neverRules {
		b.WriteString("- " + r + "\n")
	}
	return b.String()
}
