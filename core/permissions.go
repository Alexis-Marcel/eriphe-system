package main

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A permission makes one tool On approval free for one task, in one
// account, until the task ends. It is the user's to give, on a card whose
// words are code's; whoever asks names the tool, never its scope in words:
//
//   - At launch, the one who launches names those the task will need
//     (runRequest.Permissions): one card asks them all (task_start.go).
//   - Later, the task asks one (ask_permission), or just calls the tool:
//     the card then asks that one call (askTaskCall, access_card.go).
//   - A skill is a task that comes back: its SKILL.md names them, the user
//     approves them with the version, and every task that follows it has
//     them. A yes given during a run is for that call alone.
//   - A task launched by another (a step) gets those its launcher holds
//     without a card, when they are named for it: never more than it.
//
// A permission never beats Never, nor lifts a hold (decideWith).

// permissionsMax is the most permissions one launch names.
const permissionsMax = 10

// permissionNeed reads a permission as named, "server.tool" and maybe an
// account after a space, with the value the user set on it now.
func (c *core) permissionNeed(named string) (accessNeed, string, error) {
	ref, account, _ := strings.Cut(strings.TrimSpace(named), " ")
	account = strings.TrimSpace(account)
	if n, value, err := c.accessPermission(ref, account); err != nil {
		return accessNeed{}, "", err
	} else if n != nil { // a category of an access, in a place (lent_access_grid.go)
		return *n, value, nil
	}
	server, tool, ok := strings.Cut(ref, ".")
	if !ok || server == "" || tool == "" {
		return accessNeed{}, "", fmt.Errorf("permission %q: name one tool, server.tool (list_tools)", named)
	}
	u := c.pool.get(server)
	if u == nil {
		return accessNeed{}, "", fmt.Errorf("permission %q: %s is not a catalog server (list_tools)", named, server)
	}
	t := u.toolByClaudeName(tool)
	if t == nil {
		return accessNeed{}, "", fmt.Errorf("permission %q: %s has no such tool (list_tools)", named, server)
	}
	n := accessNeed{Server: server, Category: toolCategory(t), Tool: t.Name}
	if server == foldersServer {
		n.Category = catChange
		if slices.Contains(folderReadTools, t.Name) {
			n.Category = catRead
		}
		f, err := c.store.folder(account)
		if err != nil {
			return n, "", fmt.Errorf("permission %q: name the folder after the tool (list_folders)", named)
		}
		n.Account = f.Name
		return n, c.folderCase(f, n.Category), nil
	}
	accounts := u.srv.accountAccesses()
	if len(accounts) == 0 {
		if account != "" {
			return n, "", fmt.Errorf("permission %q: %s has no accounts to choose from", named, server)
		}
		return n, permissionValue(u.srv, u.srv.baseAccess(), t), nil
	}
	names := slices.Sorted(maps.Keys(accounts))
	if account == "" && len(names) == 1 {
		account = names[0]
	}
	i := slices.IndexFunc(names, func(a string) bool { return strings.EqualFold(a, account) })
	if i < 0 {
		return n, "", fmt.Errorf("permission %q: name the account after the tool, one of %s", named, strings.Join(names, ", "))
	}
	n.Account = names[i]
	return n, permissionValue(u.srv, accounts[n.Account], t), nil
}

// permissionValue is the value a tool has for a permission: a's, but on a
// server whose places (a repository, a calendar) have values of their own,
// On approval when one of them is. A call in a place at Never stays refused.
func permissionValue(srv Server, a serverAccess, t *mcp.Tool) string {
	_, value := a.of(t)
	_, places, _ := srv.placeOf(nil)
	if len(places) == 0 && len(srv.PlaceGrids) == 0 {
		return value
	}
	all := []serverAccess{}
	for _, p := range places {
		all = append(all, srv.placeAccess(p))
	}
	for id := range srv.PlaceGrids {
		all = append(all, srv.argPlaceAccess(id))
	}
	for _, p := range all {
		switch _, v := p.of(t); {
		case v == gridApproval:
			return gridApproval
		case v == gridFree && value == gridNever:
			value = gridFree
		}
	}
	return value
}

// permissionNeeds are the permissions named that the user has to give: one
// for a tool already free needs nothing, one at Never is refused.
func (c *core) permissionNeeds(named []string) ([]accessNeed, error) {
	if len(named) > permissionsMax {
		return nil, fmt.Errorf("%d permissions: %d at most", len(named), permissionsMax)
	}
	var out []accessNeed
	for _, p := range named {
		n, value, err := c.permissionNeed(p)
		switch {
		case err != nil:
			return nil, err
		case value == gridNever:
			return nil, fmt.Errorf("permission %q: the user never allows it", p)
		case value == gridApproval && !slices.Contains(out, n):
			out = append(out, n)
		}
	}
	return out, nil
}

// permittedTools lends the tools of the permissions named, when the list
// does not already.
func permittedTools(list []ResourceRef, named []string, isAccess func(string) bool) []ResourceRef {
	out := slices.Clone(list)
	for _, p := range named {
		ref, _, _ := strings.Cut(strings.TrimSpace(p), " ")
		server, tool, ok := strings.Cut(ref, ".")
		if !ok {
			continue // permissionNeeds refuses it
		}
		if isAccess(server) { // the access itself is lent
			if !slices.ContainsFunc(out, func(e ResourceRef) bool { return e.Kind == resAccess && e.Ref == server }) {
				out = append(out, ResourceRef{Kind: resAccess, Ref: server})
			}
			continue
		}
		if !slices.ContainsFunc(out, func(e ResourceRef) bool { return e.Kind == resTool && grantAllows([]string{e.Ref}, server, tool) }) {
			out = append(out, ResourceRef{Kind: resTool, Ref: ref})
		}
	}
	return out
}

// permissionWords say what a permission is for: the tool by its title and
// its name, and where it acts.
func (c *core) permissionWords(n accessNeed, lang string) string {
	return permitWords(n, c.toolTitle(claudeToolName(n.Server, n.Tool)), lang)
}

func permitWords(n accessNeed, title, lang string) string {
	s := n.Ref()
	if title = oneLine(title); title != "" {
		s = fmt.Sprintf(tr(lang, "access.perm.tool"), truncate(title, 60), s)
	}
	if n.Account != "" {
		where := n.Account
		if n.Server == foldersServer {
			where = n.TargetIn(lang)
		}
		s = fmt.Sprintf(tr(lang, "access.perm.where"), s, where)
	}
	return s
}

// skillPermissions are those of a skill's approved version that still hold:
// one whose tool or account is gone, or is now at Never, gives nothing, and
// the skill runs without it.
func (c *core) skillPermissions(skill string, u skillUses) []string {
	var out []string
	for _, p := range u.Permissions {
		if _, err := c.permissionNeeds([]string{p}); err != nil {
			log.Printf("skill %s: %v", skill, err)
			continue
		}
		out = append(out, p)
	}
	return out
}

// skillPermissionWords say a skill's permissions on its card, a line each,
// as code resolves them now.
func (c *core) skillPermissionWords(list []string, lang string) string {
	var lines []string
	for _, p := range list {
		n, value, err := c.permissionNeed(p)
		if err != nil || value == gridNever {
			lines = append(lines, fmt.Sprintf(tr(lang, "card.skill.gone"), p))
			continue
		}
		lines = append(lines, c.permissionWords(n, lang))
	}
	return strings.Join(lines, "\n")
}

// launcher is the task that launched one, alive: what it holds, it may
// hand on. nil when none, or when it is over.
func (c *core) launcher(id string) *TaskRow {
	if id == "" {
		return nil
	}
	t, err := c.store.task(id)
	if err != nil || finished(t.State) || t.State == stateLost {
		return nil
	}
	return t
}

// launcherHolds tells whether the launcher was itself given what a task it
// launches needs.
func (c *core) launcherHolds(m *TaskRow, n startNeed) bool {
	lent := func(ok func(e ResourceRef) bool) bool { return slices.ContainsFunc(m.Resources, ok) }
	switch {
	case n.Guest != "":
		return false
	case n.Server != "":
		return c.accessGranted(m.ID, n.need())
	case n.Folder != "":
		return lent(func(e ResourceRef) bool {
			return e.Kind == resFolder && strings.EqualFold(e.Ref, n.Folder) && (e.Access == n.Access || e.Access == accessWrite)
		})
	case n.Skills:
		return lent(func(e ResourceRef) bool {
			return e.Kind == resRepo && e.TrustSkills && strings.EqualFold(repoOf(e.Ref), repoOf(n.Repo))
		})
	case n.Repo != "":
		return c.store.repoGranted(m.ID, n.Repo, cmp.Or(n.Category, catChange))
	}
	return false
}

// handOn gives task id what its launcher holds of its needs, and returns
// those left for the user. The hosts the launcher may download from go too.
func (c *core) handOn(m *TaskRow, id string, needs []startNeed) []startNeed {
	if m == nil {
		return needs
	}
	var left []startNeed
	for _, n := range needs {
		if !c.launcherHolds(m, n) {
			left = append(left, n)
			continue
		}
		switch {
		case n.Server != "":
			c.store.keepGrant(id, n.need(), byPolicy, handedOnReason)
		case n.Repo != "" && !n.Skills:
			c.store.grantRepo(id, n.Repo, cmp.Or(n.Category, catChange))
			c.store.logAccess(id, "git", gitHost, n.Repo, n.Access, decideAllow, byPolicy, "", "held by the task that launched it, "+m.ID)
		}
	}
	for _, n := range c.store.accessGrants(m.ID) {
		if n.Server == webServer && n.Category == catDownload {
			c.store.keepGrant(id, n, byPolicy, handedOnReason)
		}
	}
	return left
}

const handedOnReason = "reçu de la tâche qui l'a lancée"

func launcherKey(task string) string { return "task_launcher:" + task }

type askPermissionIn struct {
	Tool    string `json:"tool" jsonschema:"the tool, server.tool"`
	Account string `json:"account,omitempty" jsonschema:"the account it acts in, when the server has several"`
}

const askPermissionText = "Ask the user to let you use a tool On approval freely until you end, when you will call it several times (archive twenty mails). For a single call, just call the tool: its card shows the user exactly that call. A card asks them; go on with the rest, you are told what they say."

// askPermission is ask_permission as a task calls it.
func (c *core) askPermission(task string, in askPermissionIn) (map[string]any, error) {
	t, err := c.store.task(task)
	if err != nil {
		return nil, err
	}
	if c.runOfTask(task) != nil {
		return nil, errors.New("a skill's run asks for one action at a time: call the tool, it is kept on a card")
	}
	n, value, err := c.permissionNeed(strings.TrimSpace(in.Tool) + " " + strings.TrimSpace(in.Account))
	if err != nil {
		return nil, err
	}
	allowed := map[string]any{"state": "allowed", "note": "You may use it freely: call it (use_tool when it is not among your own)."}
	switch {
	case value == gridNever:
		return nil, errors.New("the user never allows this tool: do otherwise")
	case n.Tool == "" && slices.ContainsFunc(t.Resources, func(e ResourceRef) bool { return e.Kind == resAccess && e.Ref == n.Server && e.Hold }),
		n.Tool != "" && heldTool(t.Resources, n.Server, n.Tool):
		return nil, errors.New("this tool is held back: call it, and its release is asked")
	case value == gridFree, c.accessGranted(task, n):
		return allowed, nil
	}
	if m := c.launcher(c.store.get(launcherKey(task))); m != nil && c.accessGranted(m.ID, n) {
		c.store.keepGrant(task, n, byPolicy, handedOnReason)
		return allowed, nil
	}
	if len(c.asksWhere(`task_id = ? AND server = ? AND category = ? AND tool = ? AND account = ? AND call = '' AND state = ?`,
		task, n.Server, n.Category, n.Tool, n.Account, startProposed)) == 0 {
		c.newAccessAsk(accessQuestion{TaskID: task, Need: n})
	}
	return map[string]any{"state": "asked", "note": "A card asks the user. Go on with the rest: you are told what they say."}, nil
}

// asksPending tells whether a task waits for what it asked the user (a
// permission, a source, a call eriphe-core makes for it): its turn's end is not its end, the answer wakes it.
func (c *core) asksPending(task string) bool {
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM access_asks WHERE task_id = ? AND permission_id = '' AND refs = '' AND run = 0 AND batch = 0 AND state = ?`,
		task, startProposed).Scan(&n)
	return n > 0
}
