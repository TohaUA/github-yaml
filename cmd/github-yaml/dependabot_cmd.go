package main

import (
	"fmt"
	"io"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// cmdDependabot renders the same file the API step proposes, without contacting GitHub.
func cmdDependabot(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("dependabot", stderr)
	repo := fl.String("repo", "", "repository whose Dependabot configuration to print")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if err := config.ValidRepoName(*repo); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	desired, err := repofile.Dependabot(*dir, *repo)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	if desired.Content == "" {
		fmt.Fprintf(stderr, "repos/%s: Dependabot file is unmanaged\n", *repo)
		return exitFindings
	}
	fmt.Fprint(stdout, desired.Content)
	return 0
}
