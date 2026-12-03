# Planted defect for TestPermTable_ReportsMismatch

The engine README PAT table with one cell changed: Variables, write PAT, is `read` (the data says `read and write`). permTableDiff must report that row and only it.

| Permission | read PAT | write PAT | For |
|---|---|---|---|
| Metadata | read | read | repositories, collaborators, rulesets, private vulnerability reporting |
| Administration | read | read and write | repository settings, branch protection, rulesets, collaborators and invitations, deploy keys, environments, Actions permissions, fork pull request approval, vulnerability alerts, Dependabot security updates, code scanning default setup |
| Actions | read | read | environments and their deployment branch policies |
| Contents | read and write (GitHub shows merge settings only to contents:write) | read and write | merge settings (`GET /repos/{owner}/{repo}` returns them only with Contents read and write), the state branch (the write PAT pushes it), `.github/dependabot.yml` |
| Issues (or Pull requests) | read | read and write | labels |
| Pages | read (only when a repository sets pages) | read and write (only when a repository sets pages) | GitHub Pages sites |
| Variables | read | read | Actions variables |

