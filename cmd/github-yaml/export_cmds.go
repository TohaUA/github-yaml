package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/export"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/migrate"
	"github.com/TohaUA/github-yaml/internal/scaffold"
)

func writeFiles(dir string, files map[string][]byte, stdout io.Writer) error {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		full := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, files[n], 0o644); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "wrote", n)
	}
	return nil
}

// cmdExport writes live GitHub state as YAML and import maps. It only
// reads GitHub (REST GET, read-only GraphQL), with the token from GH_TOKEN
// (the Taskfile passes the operator's `gh auth token`) or GITHUB_TOKEN.
func cmdExport(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("export", stderr)
	repo := fl.String("repo", "", "export one repository: repos/R.yaml and imports/R.json")
	org := fl.Bool("org", false, "export the organization: org/*.yaml and imports/org.json")
	admins := fl.String("protected-admins", "", "with --org: comma-separated admin logins that may never be removed or demoted")
	if err := fl.Parse(args); err != nil {
		return exitError
	}
	if *repo != "" && *org {
		fmt.Fprintln(stderr, "export: pass --repo R or --org, not both")
		return exitError
	}
	if *repo != "" {
		if err := config.ValidRepoName(*repo); err != nil {
			fmt.Fprintln(stderr, "export:", err)
			return exitError
		}
	}
	var protected []string
	for _, a := range strings.Split(*admins, ",") {
		if a = strings.TrimSpace(a); a != "" {
			protected = append(protected, a)
		}
	}
	if *org && len(protected) == 0 {
		fmt.Fprintln(stderr, "export: --org needs --protected-admins a,b (the admins org.yaml protects)")
		return exitError
	}
	if !*org && len(protected) > 0 {
		fmt.Fprintln(stderr, "export: --protected-admins only applies with --org")
		return exitError
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "export:", err)
		return exitError
	}
	if *org && cfg.Kind != "org" {
		fmt.Fprintf(stderr, "export: --org needs an org config repo; %s is kind %s\n", cfg.Owner, cfg.Kind)
		return exitError
	}
	client, err := ghapi.NewFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, "export:", err)
		return exitError
	}
	export.EngineVersion = engineVersion()

	if *org {
		files, imp, uns, err := export.Org(client, cfg.Owner, protected)
		if err != nil {
			fmt.Fprintln(stderr, "export:", err)
			return exitError
		}
		files["imports/org.json"] = imp
		if err := writeFiles(*dir, files, stdout); err != nil {
			fmt.Fprintln(stderr, "export:", err)
			return exitError
		}
		printUnsupported(stdout, "org", uns)
		return 0
	}

	repos := []string{*repo}
	if *repo == "" {
		if repos, err = listRepos(context.Background(), client, cfg); err != nil {
			fmt.Fprintln(stderr, "export:", err)
			return exitError
		}
		slices.Sort(repos)
	}
	code := 0
	for _, r := range repos {
		// A listed name is checked like a flag before it names a file.
		if err := config.ValidRepoName(r); err != nil {
			fmt.Fprintf(stderr, "export: %v\n", err)
			code = exitError
			continue
		}
		y, imp, uns, err := export.Repo(client, cfg.Owner, cfg.Kind, r)
		if err == nil {
			err = writeFiles(*dir, map[string][]byte{"repos/" + r + ".yaml": y, "imports/" + r + ".json": imp}, stdout)
		}
		if err != nil {
			fmt.Fprintf(stderr, "export: %s: %v\n", r, err)
			code = exitError
			continue
		}
		printUnsupported(stdout, r, uns)
	}
	return code
}

func printUnsupported(w io.Writer, stack string, uns []string) {
	for _, u := range uns {
		fmt.Fprintf(w, "unsupported: %s: %s\n", stack, u)
	}
}

func cmdInit(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("init", flag.ContinueOnError)
	fl.SetOutput(stderr)
	dir := fl.String("dir", ".", "directory of the new config repository")
	var o scaffold.InitOptions
	fl.StringVar(&o.Owner, "owner", "", "GitHub user or organization login (required)")
	fl.StringVar(&o.Kind, "kind", "", "user | org (required)")
	fl.StringVar(&o.Bucket, "bucket", "", "S3 state bucket (required)")
	fl.StringVar(&o.Endpoint, "endpoint", "", "S3 endpoint URL (required)")
	fl.StringVar(&o.Region, "region", "", "S3 region (required)")
	fl.StringVar(&o.KeyPrefix, "key-prefix", "", "state key prefix, e.g. github/<owner> (required)")
	fl.StringVar(&o.Module, "module", "", "Go module path of the config repo (default github.com/<owner>/github-config)")
	fl.StringVar(&o.EngineVersion, "engine-version", "", "engine release to pin (default: the running version)")
	if err := fl.Parse(args); err != nil {
		return exitError
	}
	var missing []string
	for _, f := range []struct{ name, v string }{
		{"owner", o.Owner}, {"kind", o.Kind}, {"bucket", o.Bucket}, {"endpoint", o.Endpoint},
		{"region", o.Region}, {"key-prefix", o.KeyPrefix},
	} {
		if f.v == "" {
			missing = append(missing, "--"+f.name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "init: missing %s\n", strings.Join(missing, ", "))
		return exitError
	}
	if o.EngineVersion == "" {
		o.EngineVersion = engineVersion()
	}
	if err := scaffold.Init(*dir, o); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	fmt.Fprintf(stdout, "created config repository in %s (engine %s); next: fill in op.env, then export\n", *dir, o.EngineVersion)
	return 0
}

func cmdUpgrade(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("upgrade", stderr)
	from := fl.String("from", "", "engine version the config was written for (default: read from the $schema headers)")
	if err := fl.Parse(args); err != nil {
		return exitError
	}
	to := engineVersion()
	switch to {
	case "", "(devel)", "(unknown)":
		fmt.Fprintf(stderr, "upgrade: this engine build has no release version (%q); run the version pinned in go.mod (go tool github-yaml upgrade)\n", to)
		return exitError
	}
	f := *from
	if f == "" {
		var err error
		if f, err = migrate.ConfigVersion(*dir); err != nil {
			fmt.Fprintln(stderr, "upgrade:", err)
			return exitError
		}
		if f == "main" {
			fmt.Fprintln(stderr, "upgrade: the $schema headers name main (written by a development build); pass --from vX.Y.Z")
			return exitError
		}
	}
	changed, err := migrate.Run(*dir, f, to)
	if err != nil {
		fmt.Fprintln(stderr, "upgrade:", err)
		return exitError
	}
	for _, c := range changed {
		fmt.Fprintln(stdout, "updated", c)
	}
	if len(changed) == 0 {
		fmt.Fprintf(stdout, "config is already at %s\n", to)
	}
	return 0
}
