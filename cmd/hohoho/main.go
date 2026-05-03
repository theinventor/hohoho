// hohoho: harness CLI for talking to the proxy.
//
// Public subcommands:
//   list                          - show workspaces + sessions
//   send <workspace> "<text>"     - send a message to a workspace's active session
//   watch <workspace>             - tail JSONL for that workspace's active session
//   busy                          - show which workspaces are mid-turn
//   repos                         - list available repos (read-only)
//
// Internal/disabled subcommands:
//   - `new` is intentionally NOT exposed in usage. Workspace creation works at
//     the DB+git level but Conductor's GUI doesn't refresh its sidebar
//     automatically (see WORKLOG.md). For new workspaces, use the deep-link
//     flow in the spawn-conductor skill instead — that's hands-free and works
//     end-to-end. The cmdNew code is kept here for future revival once the
//     GUI refresh path is solved.
package main

import (
	"bufio"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const harnessSock = "/tmp/hohoho-harness.sock"

func dbPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library/Application Support/com.conductor.app/conductor.db")
}

func openDB() (*sql.DB, error) {
	// Read-only; URI form so we can pass mode=ro.
	dsn := fmt.Sprintf("file:%s?mode=ro&_journal_mode=WAL", dbPath())
	return sql.Open("sqlite3", dsn)
}

func openDBRW() (*sql.DB, error) {
	// Read-write. Conductor uses WAL mode so concurrent reads/writes work.
	dsn := fmt.Sprintf("file:%s?_journal_mode=WAL&_busy_timeout=5000", dbPath())
	return sql.Open("sqlite3", dsn)
}

// genUUID returns a UUIDv4 string.
func genUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

type repoRow struct {
	ID            string
	Name          string
	RootPath      string
	DefaultBranch string
	SetupScript   sql.NullString
}

func loadRepo(name string) (*repoRow, error) {
	db, err := openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	row := db.QueryRow(`SELECT id, name, root_path, COALESCE(default_branch,'main'), setup_script
	                    FROM repos WHERE name = ? AND COALESCE(hidden,0)=0`, name)
	var r repoRow
	if err := row.Scan(&r.ID, &r.Name, &r.RootPath, &r.DefaultBranch, &r.SetupScript); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("repo not found: %s", name)
		}
		return nil, err
	}
	return &r, nil
}

func loadRepos() ([]repoRow, error) {
	db, err := openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, name, root_path, COALESCE(default_branch,'main'), setup_script
	                       FROM repos WHERE COALESCE(hidden,0)=0 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repoRow
	for rows.Next() {
		var r repoRow
		if err := rows.Scan(&r.ID, &r.Name, &r.RootPath, &r.DefaultBranch, &r.SetupScript); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func githubUser() string {
	// Try gh first, fall back to git config user.email's local-part.
	if out, err := exec.Command("gh", "api", "user", "--jq", ".login").Output(); err == nil {
		s := strings.TrimSpace(string(out))
		if s != "" {
			return s
		}
	}
	if out, err := exec.Command("git", "config", "--global", "user.email").Output(); err == nil {
		s := strings.TrimSpace(string(out))
		if i := strings.Index(s, "@"); i > 0 {
			return s[:i]
		}
	}
	return "user"
}

func runGit(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

type workspaceRow struct {
	WorkspaceID    string
	DirectoryName  string
	RepoName       string
	DerivedStatus  string
	SessionID      sql.NullString
	SessionStatus  sql.NullString
	SessionTitle   sql.NullString
	AgentType      sql.NullString
	LastUserMsg    sql.NullString
	UpdatedAt      string
}

const wsQuery = `
SELECT w.id, w.directory_name, COALESCE(r.name, ''), COALESCE(w.derived_status,''),
       w.active_session_id, s.status, s.title, s.agent_type, s.last_user_message_at,
       w.updated_at
FROM workspaces w
LEFT JOIN sessions s ON s.id = w.active_session_id
LEFT JOIN repos r ON r.id = w.repository_id
WHERE w.updated_at > datetime('now','-30 days')
ORDER BY w.updated_at DESC
`

func loadWorkspaces() ([]workspaceRow, error) {
	db, err := openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(wsQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workspaceRow
	for rows.Next() {
		var w workspaceRow
		if err := rows.Scan(&w.WorkspaceID, &w.DirectoryName, &w.RepoName, &w.DerivedStatus,
			&w.SessionID, &w.SessionStatus, &w.SessionTitle, &w.AgentType, &w.LastUserMsg,
			&w.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func findWorkspace(name string) (*workspaceRow, error) {
	all, err := loadWorkspaces()
	if err != nil {
		return nil, err
	}
	// Exact match first, then case-insensitive prefix.
	for i := range all {
		if all[i].DirectoryName == name {
			return &all[i], nil
		}
	}
	lower := strings.ToLower(name)
	for i := range all {
		if strings.HasPrefix(strings.ToLower(all[i].DirectoryName), lower) {
			return &all[i], nil
		}
	}
	return nil, fmt.Errorf("workspace not found: %s", name)
}

func cwdFor(w *workspaceRow) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "conductor/workspaces", w.RepoName, w.DirectoryName)
}

func cmdList() error {
	ws, err := loadWorkspaces()
	if err != nil {
		return err
	}
	fmt.Printf("%-22s %-18s %-12s %-30s %s\n", "WORKSPACE", "REPO", "STATUS", "TITLE", "SESSION")
	for _, w := range ws {
		title := w.SessionTitle.String
		if len(title) > 30 {
			title = title[:30]
		}
		status := w.SessionStatus.String
		if status == "" {
			status = "-"
		}
		sid := "-"
		if w.SessionID.Valid {
			sid = w.SessionID.String[:8]
		}
		fmt.Printf("%-22s %-18s %-12s %-30s %s\n",
			w.DirectoryName, w.RepoName, status, title, sid)
	}
	return nil
}

func cmdSend(workspace, text string) error {
	w, err := findWorkspace(workspace)
	if err != nil {
		return err
	}
	if !w.SessionID.Valid {
		return fmt.Errorf("workspace %s has no active session — open it in Conductor first", w.DirectoryName)
	}
	cwd := cwdFor(w)
	agent := w.AgentType.String
	if agent == "" {
		agent = "claude"
	}

	conn, err := net.Dial("unix", harnessSock)
	if err != nil {
		return fmt.Errorf("dial proxy at %s: %w (is the proxy installed and conductor running?)", harnessSock, err)
	}
	defer conn.Close()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "query",
		"params": map[string]any{
			"type":      "query",
			"id":        w.SessionID.String,
			"agentType": agent,
			"prompt":    text,
			"options": map[string]any{
				"cwd":                  cwd,
				"model":                "sonnet",
				"permissionMode":       "default",
				"fastMode":             false,
				"requiresToolApprovals": false,
			},
		},
	}
	data, _ := json.Marshal(req)
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	// Read until we see the response with id=1 OR a useful event.
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	gotAck := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		// Surface notifications briefly.
		if method, ok := msg["method"].(string); ok && method == "sessionEventNotification" {
			summarizeEvent(msg)
		}
		// Response acks the send.
		if id, ok := msg["id"]; ok && asNum(id) == 1 {
			if errVal, ok := msg["error"]; ok {
				return fmt.Errorf("server error: %v", errVal)
			}
			gotAck = true
			fmt.Printf("✓ message sent to %s (session %s)\n", w.DirectoryName, w.SessionID.String[:8])
			break
		}
	}
	if !gotAck {
		return fmt.Errorf("no ack received")
	}
	return nil
}

func summarizeEvent(msg map[string]any) {
	params, _ := msg["params"].(map[string]any)
	event, _ := params["event"].(map[string]any)
	if event == nil {
		return
	}
	t, _ := event["type"].(string)
	switch t {
	case "userMessage":
		state, _ := event["state"].(string)
		fmt.Fprintf(os.Stderr, "  · userMessage state=%s\n", state)
	case "agent":
		raw, _ := event["rawPayload"].(map[string]any)
		if raw == nil {
			return
		}
		sub, _ := raw["type"].(string)
		fmt.Fprintf(os.Stderr, "  · agent.%s\n", sub)
	}
}

func asNum(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return -1
}

func cmdBusy() error {
	ws, err := loadWorkspaces()
	if err != nil {
		return err
	}
	any := false
	for _, w := range ws {
		st := w.SessionStatus.String
		if st == "working" || st == "cancelling" {
			any = true
			fmt.Printf("%-22s %s  (session %s)\n", w.DirectoryName, st, w.SessionID.String[:8])
		}
	}
	if !any {
		fmt.Println("(no workspaces busy)")
	}
	return nil
}

func cmdRepos() error {
	repos, err := loadRepos()
	if err != nil {
		return err
	}
	fmt.Printf("%-22s %-50s %s\n", "REPO", "ROOT_PATH", "DEFAULT_BRANCH")
	for _, r := range repos {
		fmt.Printf("%-22s %-50s %s\n", r.Name, r.RootPath, r.DefaultBranch)
	}
	return nil
}

// cmdNew creates a new workspace + session for a repo.
//
// Steps replicate what Conductor does in the GUI:
//  1. Resolve repo by name.
//  2. Pick a workspace directory_name (user-supplied or auto).
//  3. Create the worktree dir (refuse if exists).
//  4. `git worktree add -b <user>/<dir> <path> <parent>` from the repo root.
//  5. Insert workspaces row (state='ready', linked to repo).
//  6. Insert sessions row (status='idle', agent_type='claude').
//  7. UPDATE workspaces SET active_session_id = <session_id>.
//  8. If a prompt was given, send it via the proxy.
//
// We do NOT (yet) run repo.setup_script or copy gitignored files. Those are
// optional; Conductor's GUI does them but the agent can also re-run setup
// from inside the new session if needed.
func cmdNew(args []string) error {
	// Reorder args so flags can appear before OR after the positional repo.
	flagsTakeValue := map[string]bool{
		"--name": true, "--branch": true, "--prompt": true, "--agent": true, "--model": true,
		"-name": true, "-branch": true, "-prompt": true, "-agent": true, "-model": true,
	}
	var flagArgs, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if !strings.Contains(a, "=") && flagsTakeValue[a] && i+1 < len(args) {
				flagArgs = append(flagArgs, args[i+1])
				i++
			}
		} else {
			positional = append(positional, a)
		}
	}

	fs := flag.NewFlagSet("new", flag.ExitOnError)
	var name, parent, prompt, agentType, model string
	fs.StringVar(&name, "name", "", "workspace directory name (default: auto-generated)")
	fs.StringVar(&parent, "branch", "", "parent branch to fork from (default: repo default)")
	fs.StringVar(&prompt, "prompt", "", "first message to send (optional)")
	fs.StringVar(&agentType, "agent", "claude", "agent type: claude or codex")
	fs.StringVar(&model, "model", "sonnet", "model to use")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if len(positional) < 1 {
		return fmt.Errorf("usage: hohoho new <repo> [--name NAME] [--branch PARENT] [--prompt MSG] [--agent claude|codex] [--model MODEL]")
	}
	repoName := positional[0]

	repo, err := loadRepo(repoName)
	if err != nil {
		return err
	}

	// Auto-pick a name if needed.
	if name == "" {
		name = fmt.Sprintf("hohoho-%d", time.Now().Unix())
	}
	if strings.ContainsAny(name, "/ \t\\") {
		return fmt.Errorf("name must not contain spaces or slashes: %q", name)
	}

	// Verify name is not already taken.
	{
		db, err := openDB()
		if err != nil {
			return err
		}
		var existing string
		err = db.QueryRow(`SELECT directory_name FROM workspaces WHERE repository_id=? AND directory_name=?`,
			repo.ID, name).Scan(&existing)
		db.Close()
		if err == nil {
			return fmt.Errorf("workspace name already in use: %s/%s", repo.Name, name)
		} else if err != sql.ErrNoRows {
			return err
		}
	}

	if parent == "" {
		parent = repo.DefaultBranch
	}

	user := githubUser()
	branch := fmt.Sprintf("%s/%s", user, name)
	home, _ := os.UserHomeDir()
	worktreePath := filepath.Join(home, "conductor/workspaces", repo.Name, name)

	if _, err := os.Stat(worktreePath); err == nil {
		return fmt.Errorf("worktree path already exists: %s", worktreePath)
	}

	// Verify the parent branch exists in the repo.
	if _, err := gitOutput(repo.RootPath, "rev-parse", "--verify", parent); err != nil {
		return fmt.Errorf("parent branch %q not found in %s — try `git fetch origin && git branch %s origin/%s`",
			parent, repo.Name, parent, parent)
	}

	// Verify the new branch doesn't already exist.
	if _, err := gitOutput(repo.RootPath, "rev-parse", "--verify", branch); err == nil {
		return fmt.Errorf("branch %q already exists in %s", branch, repo.Name)
	}

	// Ensure parent worktree dir exists.
	if err := os.MkdirAll(filepath.Dir(worktreePath), 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(worktreePath), err)
	}

	fmt.Fprintf(os.Stderr, "creating worktree at %s on branch %s (from %s)…\n", worktreePath, branch, parent)
	if err := runGit(repo.RootPath, "worktree", "add", "-b", branch, worktreePath, parent); err != nil {
		return err
	}

	// Insert DB rows.
	workspaceID := genUUID()
	sessionID := genUUID()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	createdAt := time.Now().UTC().Format("2006-01-02 15:04:05")

	db, err := openDBRW()
	if err != nil {
		return fmt.Errorf("open db rw: %w", err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// workspaces row
	_, err = tx.Exec(`
		INSERT INTO workspaces (
			id, repository_id, directory_name, branch,
			created_at, updated_at, unread, placeholder_branch_name,
			state, initialization_parent_branch, big_terminal_mode,
			intended_target_branch, derived_status, initialization_files_copied,
			DEPRECATED_archived
		) VALUES (?, ?, ?, ?, ?, ?, 0, ?, 'ready', ?, 0, ?, 'in-progress', 0, 0)`,
		workspaceID, repo.ID, name, branch,
		createdAt, now, branch, parent, parent)
	if err != nil {
		// If something fails, try to clean up the worktree we just created.
		_ = runGit(repo.RootPath, "worktree", "remove", "--force", worktreePath)
		_ = runGit(repo.RootPath, "branch", "-D", branch)
		return fmt.Errorf("insert workspace: %w", err)
	}

	// sessions row. claude_session_id matches id (Conductor's convention for claude).
	claudeSessionID := sessionID
	if agentType != "claude" {
		claudeSessionID = "" // codex generates its own on first turn
	}
	_, err = tx.Exec(`
		INSERT INTO sessions (
			id, status, claude_session_id, unread_count, freshly_compacted,
			context_token_count, created_at, updated_at,
			is_compacting, model, permission_mode,
			workspace_id, is_hidden, agent_type, title, fast_mode
		) VALUES (?, 'idle', ?, 0, 0, 0, ?, ?, 0, ?, 'default', ?, 0, ?, 'New session', 0)`,
		sessionID, claudeSessionID, createdAt, now, model, workspaceID, agentType)
	if err != nil {
		_ = runGit(repo.RootPath, "worktree", "remove", "--force", worktreePath)
		_ = runGit(repo.RootPath, "branch", "-D", branch)
		return fmt.Errorf("insert session: %w", err)
	}

	// Link active session to workspace.
	if _, err := tx.Exec(`UPDATE workspaces SET active_session_id=?, updated_at=? WHERE id=?`,
		sessionID, now, workspaceID); err != nil {
		_ = runGit(repo.RootPath, "worktree", "remove", "--force", worktreePath)
		_ = runGit(repo.RootPath, "branch", "-D", branch)
		return fmt.Errorf("link session: %w", err)
	}

	if err := tx.Commit(); err != nil {
		_ = runGit(repo.RootPath, "worktree", "remove", "--force", worktreePath)
		_ = runGit(repo.RootPath, "branch", "-D", branch)
		return fmt.Errorf("commit: %w", err)
	}

	fmt.Printf("✓ created workspace %s/%s\n", repo.Name, name)
	fmt.Printf("  worktree:  %s\n", worktreePath)
	fmt.Printf("  branch:    %s (from %s)\n", branch, parent)
	fmt.Printf("  session:   %s (%s/%s)\n", sessionID[:8], agentType, model)

	if prompt != "" {
		fmt.Fprintln(os.Stderr, "sending initial prompt…")
		// Reuse cmdSend, but we have to look up by name now that the row exists.
		if err := cmdSend(name, prompt); err != nil {
			return fmt.Errorf("workspace created but initial prompt failed: %w", err)
		}
	}
	return nil
}

func cmdWatch(workspace string) error {
	w, err := findWorkspace(workspace)
	if err != nil {
		return err
	}
	if !w.SessionID.Valid {
		return fmt.Errorf("no active session for %s", w.DirectoryName)
	}
	cwd := cwdFor(w)
	encoded := strings.ReplaceAll(cwd, "/", "-")
	home, _ := os.UserHomeDir()
	jsonl := filepath.Join(home, ".claude/projects", encoded, w.SessionID.String+".jsonl")
	if _, err := os.Stat(jsonl); err != nil {
		return fmt.Errorf("transcript not found: %s", jsonl)
	}
	fmt.Fprintf(os.Stderr, "tailing %s\n", jsonl)
	// tail -f equivalent
	f, err := os.Open(jsonl)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(0, 2); err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			var d map[string]any
			if json.Unmarshal([]byte(line), &d) == nil {
				summarizeJSONL(d)
			}
		}
		if err != nil {
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func summarizeJSONL(d map[string]any) {
	t, _ := d["type"].(string)
	role, _ := d["role"].(string)
	if t == "" {
		if msg, ok := d["message"].(map[string]any); ok {
			role, _ = msg["role"].(string)
		}
	}
	if role == "" {
		role = t
	}
	fmt.Printf("[%s]\n", role)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  hohoho list                                 - list workspaces and sessions
  hohoho send <workspace> "<text>"            - send a message into an existing session
  hohoho busy                                 - show which workspaces are mid-turn
  hohoho watch <workspace>                    - tail JSONL transcript
  hohoho repos                                - list available repos

To CREATE a new workspace, use the spawn-conductor skill / conductor-async.sh
deep-link flow instead. hohoho doesn't expose workspace creation because
Conductor's GUI sidebar doesn't auto-refresh when the DB changes from outside.`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "list":
		err = cmdList()
	case "send":
		if len(os.Args) < 4 {
			usage()
		}
		err = cmdSend(os.Args[2], os.Args[3])
	case "busy":
		err = cmdBusy()
	case "watch":
		if len(os.Args) < 3 {
			usage()
		}
		err = cmdWatch(os.Args[2])
	case "repos":
		err = cmdRepos()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
