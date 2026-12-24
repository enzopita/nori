# Issue tracker: GitHub

Issues and specs for this repo live as GitHub issues. Use the `gh` CLI for all operations.

## Conventions

- **Create an issue**: `gh issue create --title "..." --body "..."`. Use a heredoc for multi-line bodies.
- **Read an issue**: `gh issue view <number> --json number,title,body,labels,comments`.
- **List issues**: `gh issue list --state open --json number,title,body,labels,comments --jq '[.[] | {number, title, body, labels: [.labels[].name], comments: [.comments[].body]}]'` with appropriate `--label` and `--state` filters.
- **Make an issue a sub-issue of a parent**: `gh issue create --parent <parent> ...`, or `gh issue edit <parent> --add-sub-issue <child>` afterwards (`gh` 2.94+). Older `gh`: `gh api --method POST repos/<owner>/<repo>/issues/<parent>/sub_issues -F sub_issue_id=<child-db-id>` (database id, as in **Blocking** below). Without sub-issues, put `Part of #<parent>` at the top of the child body.
- **Blocking**: GitHub's **native issue dependencies**, the canonical, UI-visible representation. Add an edge with `gh issue create --blocked-by <n>,<n> ...` or `gh issue edit <child> --add-blocked-by <blocker>` (`gh` 2.94+). Older `gh`: `gh api --method POST repos/<owner>/<repo>/issues/<child>/dependencies/blocked_by -F issue_id=<blocker-db-id>`, where `<blocker-db-id>` is the blocker's numeric **database id** (`gh api repos/<owner>/<repo>/issues/<n> --jq .id`, _not_ the `#number` or `node_id`). Where dependencies aren't available, fall back to a `Blocked by: #<n>, #<n>` line at the top of the child body. A ticket is unblocked when every blocker is closed.
- **Count open blockers**: `gh api repos/<owner>/<repo>/issues/<n> --jq .issue_dependencies_summary.blocked_by` (open blockers only; 0 means startable). `gh issue view <n> --json blockedBy` also lists closed blockers, so filter it: `--jq '[.blockedBy.nodes[] | select(.state == "OPEN")] | length'`.
- **Comment on an issue**: `gh issue comment <number> --body "..."`
- **Apply / remove labels**: `gh issue edit <number> --add-label "..."` / `--remove-label "..."`
- **Close**: if closing needs an explanation, post it first with `gh issue comment <number> --body "..."`, then `gh issue close <number>`. On an already-closed issue, `gh issue close --comment` drops the comment and still exits 0.

Infer the repo from `git remote -v`; `gh` does this automatically when run inside a clone.

File issues only into the user's own repo. Never file into `mattpocock/skills` (the repo these skills come from) unless the user owns it. In a fork, `gh` can default to the upstream parent, so before the first `gh issue create` of a session, check the target with `gh repo view --json nameWithOwner` and confirm it with the user if it is not their repo.

## Roadmap, sprints and progress

The user-owned GitHub Project **"Nori"** tracks planning. `gh project` needs the `project` token scope (`gh auth refresh -s project`). It is project number 1: https://github.com/users/enzopita/projects/1.

- **Spec**: one parent issue labelled `spec`, on top of its triage label. Its tickets are sub-issues, so the parent's sub-issue progress is the spec's progress.
- **Roadmap**: one repo milestone per phase. Create with `gh api repos/enzopita/nori/milestones -f title="..." -f description="..."`; assign with `gh issue edit <n> --milestone "..."`. Give a ticket the same milestone as its spec.
- **Roadmap for readers**: the sections "Roadmap" of `README.md` and "Roteiro" of `README.pt-BR.md` have the features of each phase. The pull request that finishes a feature ticks its box in both files, if a test proves the feature. When a milestone changes, change both sections with it.
- **Sprint**: the Project's `Sprint` iteration field, one week starting Monday. Set only when the user commits the ticket to a sprint. Specs don't get a sprint; their tickets do.
- **Priority**: `P0` (blocks the current phase), `P1` (needed for the phase), `P2` (can slip).
- **Status**: `Backlog` (not startable yet), `Ready` (fully specified, no open blockers), `In progress` (claimed), `In review` (PR open), `Done` (issue closed).

Triage labels say whether a ticket is specified; `Status` says where the work is.

Keep the Project current as part of the work:

- **After creating an issue**: `gh project item-add 1 --owner enzopita --url <issue-url>`, then set `Status`.
- **After claiming, opening a PR, or closing**: update `Status`.
- **Once a ticket or PR is verified** (every acceptance criterion has evidence and CI is green on the pushed commit), do this without asking:
  - Tick its checkboxes, and correct its body where the work made it wrong. A criterion without evidence stays unticked and the ticket stays open; tell the user which one.
  - Comment only what a reader cannot get from the body, the commits or CI, such as where the work is when nothing links to it.
  - Close the ticket, and set to `Ready` the tickets it was the last to block.
- **Set a field**: `gh project item-edit 1 --owner enzopita --url <issue-url> --field "Status" --value "In progress"`, one field per call.
- **Set the sprint**: `gh project item-edit --id <item-id> --project-id <project-id> --field-id <sprint-field-id> --iteration-id <iteration-id>`. Get item ids from `gh project item-list 1 --owner enzopita --format json`, and the rest from `gh api graphql -f query='{user(login:"enzopita"){projectV2(number:1){id field(name:"Sprint"){... on ProjectV2IterationField{id configuration{iterations{id title startDate duration}}}}}}}'`.

## Pull requests as a triage surface

**PRs as a request surface: no.** _(Set to `yes` if this repo treats external PRs as feature requests; `/triage` reads this flag.)_

When set to `yes`, PRs run through the same labels and states as issues, using the `gh pr` equivalents:

- **Read a PR**: `gh pr view <number>`, then `gh pr view <number> --comments` (off a TTY, `--comments` prints only the comments, not the body), and `gh pr diff <number>` for the diff.
- **List external PRs for triage**: `gh api --paginate 'repos/{owner}/{repo}/pulls?state=open' --jq '.[] | select(.author_association | IN("OWNER","MEMBER","COLLABORATOR") | not) | {number, title, author: .user.login, author_association, labels: [.labels[].name]}'`.
- **Comment / label / close**: `gh pr comment`, `gh pr edit --add-label`/`--remove-label`, `gh pr close`.

GitHub shares one number space across issues and PRs, so a bare `#42` may be either: resolve with `gh pr view 42` and fall back to `gh issue view 42`.

## When a skill says "publish to the issue tracker"

Create a GitHub issue. Add it to the Project as described in **Roadmap, sprints and progress**; label it `spec` if it is a spec.

## When a skill says "fetch the relevant ticket"

Read it as in **Read an issue** above.

## Wayfinding operations

Used by `/wayfinder`. The **map** is a single issue with **child** issues as tickets.

- **Map**: a single issue labelled `wayfinder:map`, holding the Notes / Decisions-so-far / Fog body. `gh issue create --label wayfinder:map`.
- **Child ticket**: an issue linked to the map as a GitHub sub-issue (see **Make an issue a sub-issue of a parent**). Where sub-issues aren't enabled, add the child to a task list in the map body and put `Part of #<map>` at the top of the child body. Labels: `wayfinder:<type>` (`research`/`prototype`/`grilling`/`task`). Once claimed, the ticket is assigned to the driving dev.
- **Blocking**: see **Blocking** under Conventions.
- **Frontier query**: list the map's open sub-issues with no assignee and no open blocker, in map order; the first wins. `gh api --paginate repos/{owner}/{repo}/issues/<map>/sub_issues --jq '.[] | select(.state == "open" and (.assignees | length) == 0 and .issue_dependencies_summary.blocked_by == 0) | "#\(.number) \(.title)"'`. Without sub-issues, read the children from the map's task list instead, and drop any with an assignee or an open issue in its `Blocked by` line.
- **Claim**: `gh issue edit <n> --add-assignee @me`, the session's first write.
- **Resolve**: `gh issue comment <n> --body "<answer>"`, then `gh issue close <n>`, then add a context pointer (gist + link) under the map's `## Decisions so far` heading.
