// Claude Desktop's Cowork mode runs Claude Code in a VM with one config directory per session, so
// its transcripts live outside ~/.claude/projects and none of the Claude Code hooks fire for them.
// A launchd job ships them instead, and only for the Claude accounts this person picked.
package main

import (
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const coworkLabel = "com.csa.cowork"

// coworkQuiet: Cowork has no SessionEnd, so a transcript ships once it has been idle this long.
const coworkQuiet = 15 * time.Minute

type coworkSession struct {
	path    string
	mtime   time.Time
	account string // the Claude account the session ran as; "" when its config names none
}

func coworkRoot() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "Claude", "local-agent-mode-sessions")
}

// coworkSessions maps session id to transcript for every Cowork session under root. A transcript is
// <session>/.claude/projects/<slug>/<id>.jsonl, and its account is the session's own
// <session>/.claude/.claude.json, the file Claude Code keeps at ~/.claude.json.
func coworkSessions(root string) map[string]coworkSession {
	out := map[string]coworkSession{}
	accounts := map[string]string{}
	sep := string(filepath.Separator)
	marker := sep + ".claude" + sep + "projects" + sep
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "uploads", "uploads-tmp", "outputs", "skills-plugin", "rpm":
				return filepath.SkipDir // the user's files and Desktop's plugin cache, never transcripts
			}
			return nil
		}
		i := strings.LastIndex(p, marker)
		if i < 0 || !d.Type().IsRegular() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		conf := filepath.Join(p[:i], ".claude", ".claude.json")
		account, ok := accounts[conf]
		if !ok {
			account = claudeEmailAt(conf)
			accounts[conf] = account
		}
		out[strings.TrimSuffix(d.Name(), ".jsonl")] = coworkSession{p, info.ModTime(), account}
		return nil
	})
	return out
}

// coworkDue lists the sessions to ship now, oldest first: run as a chosen account, idle for
// coworkQuiet, and not older than the consent floor.
func coworkDue(now time.Time, all map[string]coworkSession, accounts []string, since time.Time) []string {
	var due []string
	for sid, s := range all {
		if s.account == "" || !slices.Contains(accounts, s.account) {
			continue
		}
		if now.Sub(s.mtime) < coworkQuiet || (!since.IsZero() && s.mtime.Before(since)) {
			continue
		}
		due = append(due, sid)
	}
	slices.SortFunc(due, func(a, b string) int { return all[a].mtime.Compare(all[b].mtime) })
	return due
}

// coworkAccountCounts lists the accounts with Cowork sessions on this machine, sorted, and how many
// sessions each has. Sessions with no account are left out: nothing can be chosen for them.
func coworkAccountCounts(all map[string]coworkSession) ([]string, map[string]int) {
	counts := map[string]int{}
	for _, s := range all {
		if s.account != "" {
			counts[s.account]++
		}
	}
	accounts := make([]string, 0, len(counts))
	for a := range counts {
		accounts = append(accounts, a)
	}
	slices.Sort(accounts)
	return accounts, counts
}

// parseAccountSelection reads a picker answer over the listed accounts: blank keeps current,
// "none" clears, "all" takes every listed account, numbers pick those. An answer that picks nothing
// keeps current.
func parseAccountSelection(resp string, listed, current []string) []string {
	switch strings.ToLower(strings.TrimSpace(resp)) {
	case "":
		return current
	case "none", "n":
		return nil
	}
	idxs, all := parseFolderSelection(resp, len(listed))
	if all {
		return slices.Clone(listed)
	}
	if len(idxs) == 0 {
		return current
	}
	picked := make([]string, len(idxs))
	for i, n := range idxs {
		picked[i] = listed[n-1]
	}
	return picked
}

// coworkChoiceWords says which accounts' Cowork sessions ship.
func coworkChoiceWords(accounts []string) string {
	if len(accounts) == 0 {
		return "no account's sessions ship"
	}
	return "sessions from " + strings.Join(accounts, ", ") + " ship"
}

// coworkHeld counts, per account, the sessions ~/.csa/only or ~/.csa/ignore keep here. Those rules
// match Cowork's own folder names (-sessions-<name>), so a non-empty allowlist usually holds them all.
func coworkHeld(all map[string]coworkSession) map[string]int {
	ign, only := loadIgnores(ignorePath()), loadIgnores(onlyPath())
	held := map[string]int{}
	for _, s := range all {
		if s.account != "" && excludedReason(s.path, ign, only) != "" {
			held[s.account]++
		}
	}
	return held
}

// coworkLine is one account in the picker, `cowork` and doctor: its session count and what is held.
func coworkLine(account string, counts, held map[string]int) string {
	line := fmt.Sprintf("%d session%s", counts[account], plural(counts[account]))
	if held[account] > 0 {
		line += fmt.Sprintf(", %d kept here by ~/.csa/only or ignore", held[account])
	}
	return line
}

// pickCoworkAccounts shows the accounts with Cowork sessions here and asks which of them ship.
// since is the config's sweep_from: sessions last active before it stay here.
func pickCoworkAccounts(server, identity, mode, since string, current []string) []string {
	all := coworkSessions(coworkRoot())
	listed, counts := coworkAccountCounts(all)
	held := coworkHeld(all)
	fmt.Printf("\n%s\n", bold("Claude Desktop Cowork sessions on this machine:"))
	if len(listed) == 0 {
		fmt.Printf("  %s\n", dim("none yet: use Cowork once, then pick its account here"))
	}
	for i, a := range listed {
		mark := "   "
		if slices.Contains(current, a) {
			mark = okMark() + " "
		}
		fmt.Printf("  %s%2d  %s %s\n", mark, i+1, a, dim("("+coworkLine(a, counts, held)+")"))
	}
	fmt.Printf("\nThe accounts you pick ship their Cowork sessions to %s as %s:\n"+
		"full transcripts, including what Cowork read from your files, redacted at %s.\n",
		cyan(server), bold(identity), bold(mode))
	if t, err := time.Parse(time.RFC3339, since); err == nil {
		fmt.Printf("Sessions last active before %s stay here (your history choice at setup).\n", t.Format("2006-01-02"))
	} else if since == "" {
		fmt.Println("That includes their earlier sessions (you chose to ship history at setup).")
	}
	fmt.Printf("%s\n", dim("Numbers separated by space/comma · 'all' · 'none' · blank keeps the current choice"))
	return parseAccountSelection(prompt("Ship Cowork sessions from", ""), listed, current)
}

// runCoworkShip is the scheduled job (`ship --cowork`): it ships the settled Cowork sessions of the
// chosen accounts through the same gate, markers and redaction as every other ship. The first
// server-side failure ends the run, so a dead server costs one request per run, not one per session.
func runCoworkShip() {
	server := shipGate()
	if server == "" {
		return
	}
	cfg, err := loadConfig(configPath())
	if err != nil || len(cfg.CoworkAccounts) == 0 {
		return
	}
	refreshRetention(server, cfg)
	if retentionPaused(cfg) {
		return
	}
	since, ok := sweepSince(cfg)
	if !ok {
		return
	}
	all := coworkSessions(coworkRoot())
	ign, only := loadIgnores(ignorePath()), loadIgnores(onlyPath())
	shipped := 0
	for _, sid := range coworkDue(time.Now(), all, cfg.CoworkAccounts, since) {
		if shipped >= sweepChunk {
			break
		}
		if excludedReason(all[sid].path, ign, only) != "" {
			continue
		}
		ok, down := shipOne(server, sid, all[sid].path)
		if down {
			break
		}
		if ok {
			shipped++
		}
	}
	if shipped > 0 {
		log.Printf("ship: %d Cowork session(s)", shipped)
	}
}

// runCowork is `csa-client cowork [pick]`: show, or change, whose Cowork sessions ship.
func runCowork(args []string) {
	cfg, err := loadConfig(configPath())
	if err != nil || !cfg.consentOK() {
		fatalf(exitConfig, "not set up yet. Run %s first.", cyan(selfInvocation()+" setup"))
	}
	if len(args) > 0 && args[0] == "pick" {
		if !stdinIsTTY() {
			fatalf(exitConfig, "`cowork pick` needs a terminal")
		}
		cfg.CoworkAccounts = pickCoworkAccounts(cfg.Server, cfg.Identity, cfg.redactionMode(), cfg.SweepFrom, cfg.CoworkAccounts)
		if err := saveConfig(configPath(), cfg); err != nil {
			fatalf(1, "writing %s: %v", configPath(), err)
		}
		applyCoworkSchedule(cfg)
		return
	}
	all := coworkSessions(coworkRoot())
	listed, counts := coworkAccountCounts(all)
	held := coworkHeld(all)
	if len(listed) == 0 {
		fmt.Println("No Claude Desktop Cowork sessions on this machine.")
	}
	for _, a := range listed {
		state := dim("stays here")
		if slices.Contains(cfg.CoworkAccounts, a) {
			state = "ships as " + bold(cfg.Identity)
		}
		fmt.Printf("  %s  %s  %s\n", a, dim(coworkLine(a, counts, held)), state)
	}
	if coworkScheduled() {
		fmt.Printf("Shipping every 10 minutes (launchd %s). Log: %s\n", coworkLabel, cyan(shipLogPath()))
	} else if len(cfg.CoworkAccounts) > 0 {
		fmt.Printf("%s accounts are chosen but the schedule is not installed. Run %s.\n", warnMark(), cyan(selfInvocation()+" cowork pick"))
	}
	fmt.Println(dim("Change it: csa-client cowork pick"))
}

// applyCoworkSchedule installs the launchd job when any account is chosen and removes it otherwise,
// and says which. A failure is reported, not fatal: setup calls it after the config is written.
func applyCoworkSchedule(cfg *config) {
	on := len(cfg.CoworkAccounts) > 0
	if runtime.GOOS != "darwin" {
		if on {
			fmt.Printf("%s Run %s on a schedule to ship them (automatic only on macOS so far).\n",
				warnMark(), cyan(selfInvocation()+" ship --cowork"))
		}
		return
	}
	if err := scheduleCowork(on); err != nil {
		fmt.Printf("%s Cowork schedule: %v. Retry with %s.\n", warnMark(), err, cyan(selfInvocation()+" cowork pick"))
		return
	}
	if on {
		fmt.Printf("%s Cowork sessions from %s ship every 10 minutes %s\n", okMark(),
			strings.Join(cfg.CoworkAccounts, ", "), dim("(launchd "+coworkLabel+")"))
	} else {
		fmt.Printf("%s No Cowork sessions ship from this machine.\n", okMark())
	}
}

func coworkPlistPath(home string) string {
	return filepath.Join(launchAgentsDir(home), coworkLabel+".plist")
}

func coworkScheduled() bool {
	home, _ := os.UserHomeDir()
	_, err := os.Stat(coworkPlistPath(home))
	return err == nil
}

// scheduleCowork installs (on) or removes the launchd job that runs `ship --cowork` every 10 minutes.
func scheduleCowork(on bool) error {
	home, _ := os.UserHomeDir()
	plist := coworkPlistPath(home)
	uid := strconv.Itoa(os.Getuid())
	launchctl("bootout", "gui/"+uid+"/"+coworkLabel) // fine if not loaded
	if !on {
		if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	bin, err := ensureCSAClientBinary()
	if err != nil {
		return err
	}
	xml := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key><array><string>%s</string><string>ship</string><string>--cowork</string></array>
	<key>StartInterval</key><integer>600</integer>
	<key>RunAtLoad</key><true/>
	<key>StandardOutPath</key><string>%s</string>
	<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, coworkLabel, xml(bin), xml(shipLogPath()), xml(shipLogPath()))
	if err := os.MkdirAll(filepath.Dir(shipLogPath()), 0o700); err != nil {
		return err
	}
	if f, err := os.OpenFile(shipLogPath(), os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close() // launchd would create it 0644
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plist, []byte(content), 0o644); err != nil {
		return err
	}
	if out, err := launchctl("bootstrap", "gui/"+uid, plist); err != nil {
		if out2, err2 := launchctl("load", "-w", plist); err2 != nil {
			return fmt.Errorf("launchctl bootstrap: %v (%s); launchctl load: %v (%s)",
				err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
		}
	}
	return nil
}
