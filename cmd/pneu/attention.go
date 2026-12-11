package main

// pneu account attention: says, or sets, an account's attention
// (docs/attention.md "Turning it on"). Server only: the verdicts, and the
// mail they read, are the server's.

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/config"
)

func accountAttention(args []string) error {
	fs := flag.NewFlagSet("pneu account attention", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file (default ~/.config/pneu/config.json)")
	rules := fs.Bool("rules", false, "turn attention on: your rules and the header rules alone, no model")
	model := fs.String("model", "", "judge what no rule settles with a model: claude")
	execPath := fs.String("exec", "", "judge what no rule settles with your own program, an absolute path")
	off := fs.Bool("off", false, "turn attention off")
	var github *[]string
	fs.Func("github", `the GitHub owners whose notifications may be Now, comma-separated ("" for none)`, func(v string) error {
		owners := []string{}
		for o := range strings.SplitSeq(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				owners = append(owners, o)
			}
		}
		github = &owners
		return nil
	})
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError{accountUsage}
	}
	name := pos[0]
	if !config.ValidName(name) {
		return usageError{fmt.Sprintf("bad account name %q: %s", name, config.NameRule)}
	}
	set := 0
	for _, given := range []bool{*rules, *model != "", *execPath != "", *off} {
		if given {
			set++
		}
	}
	if set > 1 {
		return usageError{"at most one of --rules, --model, --exec and --off"}
	}
	if *off && github != nil {
		return usageError{"--off turns everything off; --github needs attention on"}
	}
	var mode *config.Attention // the mode a flag asks for; nil with none
	switch {
	case *rules:
		mode = &config.Attention{}
	case *model != "":
		if *model != config.ModelClaude {
			return usageError{fmt.Sprintf("unknown --model %q: the one model is %s (--exec takes your own program)", *model, config.ModelClaude)}
		}
		mode = &config.Attention{Model: config.ModelClaude}
	case *execPath != "":
		mode = &config.Attention{Model: config.ModelExec, Exec: *execPath}
		if err := config.ValidAttention(*mode); err != nil {
			return usageError{err.Error()}
		}
		fi, err := os.Stat(*execPath)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("%s isn't an executable file", *execPath)
		}
	}
	if github != nil {
		if err := config.ValidAttention(config.Attention{GitHub: *github}); err != nil {
			return usageError{err.Error()}
		}
	}
	cfgPath, err := configPath(*cfgFlag)
	if err != nil {
		return err
	}
	if target, ok, err := clientOf(cfgPath); err != nil || ok {
		if err != nil {
			return err
		}
		return fmt.Errorf("this machine is a client of %s: attention runs on the server. Run it there: %s '~/.local/bin/pneu account attention %s ...'", target, config.SSHHint(target, false), name)
	}
	if set == 0 && github == nil {
		return showAttention(cfgPath, name, termOut{})
	}
	return doAttention(cfgPath, name, attentionChange{mode: mode, off: *off, github: github}, termOut{})
}

// attentionChange is what the flags ask: a mode (nil: keep the one there
// is), off, and the GitHub owners (nil: keep them).
type attentionChange struct {
	mode   *config.Attention
	off    bool
	github *[]string
}

// accountAttentionOf reads the config as written and finds the account.
func accountAttentionOf(cfgPath, name string) (config.Config, int, error) {
	raw, err := config.ReadRaw(cfgPath)
	if err != nil {
		return config.Config{}, -1, err
	}
	if raw.Server != nil {
		return config.Config{}, -1, fmt.Errorf("this machine is a client of %s: accounts live on the server", raw.Server.SSH)
	}
	for j, a := range raw.Accounts {
		if a.Name == name {
			return raw, j, nil
		}
	}
	return config.Config{}, -1, fmt.Errorf("no account %q in %s: run `pneu account add` first", name, cfgPath)
}

// doAttention writes the account's attention block to the config, as pneu
// account add writes it: off drops it; a mode replaces the model and
// keeps the GitHub owners; the owners alone need attention on already.
func doAttention(cfgPath, name string, ch attentionChange, o acctOut) error {
	raw, i, err := accountAttentionOf(cfgPath, name)
	if err != nil {
		return err
	}
	cur := raw.Accounts[i].Attention
	var next *config.Attention
	if !ch.off {
		switch {
		case ch.mode != nil:
			n := *ch.mode
			if cur != nil {
				n = *cur // the owners as read, a fault in them included
				n.Model, n.Exec = ch.mode.Model, ch.mode.Exec
			}
			next = &n
		case cur != nil:
			n := *cur
			next = &n
		default:
			return fmt.Errorf("attention is off for %s: turn it on first (--rules, --model claude or --exec)", name)
		}
		if ch.github != nil {
			next.SetGitHub(*ch.github)
		}
		if err := config.ValidAttention(*next); err != nil {
			return err
		}
	}
	if (cur == nil) == (next == nil) && (cur == nil || cur.Equal(*next)) {
		o.say("Attention for %s is already %s; nothing changed.", name, describeAttention(next))
		return nil
	}
	raw.Accounts[i].Attention = next
	if err := config.Write(cfgPath, raw); err != nil {
		return err
	}
	o.say("Attention for %s: %s.", name, describeAttention(next))
	if next != nil {
		o.say("%s", describeGitHub(next))
	}
	o.say("pneu reads this when it starts: systemctl --user restart pneu.service")
	return nil
}

// showAttention says the account's attention as config.json has it, and
// what pneu would make of the owner's notes.
func showAttention(cfgPath, name string, o acctOut) error {
	raw, i, err := accountAttentionOf(cfgPath, name)
	if err != nil {
		return err
	}
	att := raw.Accounts[i].Attention
	o.say("Attention for %s: %s.", name, describeAttention(att))
	if att == nil {
		return nil
	}
	o.say("%s", describeGitHub(att))
	path := filepath.Join(filepath.Dir(cfgPath), model.NotesFile)
	notes, code := model.LoadNotes(path)
	var said string
	switch {
	case code != "":
		said = "refused (" + notesWords[code] + "); the model runs without them"
	case notes != "":
		said = fmt.Sprintf("in use, %d bytes", len(notes))
	default:
		if _, err := os.Lstat(path); err == nil {
			said = "empty"
		} else {
			said = "none"
		}
	}
	if att.Model == "" {
		said += "; only a model reads them"
	}
	o.say("Your notes, %s: %s.", tildePath(path), said)
	return nil
}

// notesWords says each model.NotesCode.
var notesWords = map[model.NotesCode]string{
	model.NotesSymlink:    "it is a symlink",
	model.NotesNotRegular: "it isn't a regular file",
	model.NotesOwner:      "it isn't yours",
	model.NotesWritable:   "others can write it: chmod 600 it",
	model.NotesTooLarge:   fmt.Sprintf("it is over %d bytes", model.MaxNotes),
	model.NotesEncoding:   "it isn't UTF-8",
	model.NotesControl:    "it holds a control character other than newline and tab (a Windows line end?)",
	model.NotesUnreadable: "it can't be read",
}

// describeAttention says what a block does and where mail goes.
func describeAttention(att *config.Attention) string {
	if att == nil {
		return "off"
	}
	switch att.Model {
	case "":
		return "on, your rules and the header rules, no model"
	case config.ModelClaude:
		return "on, and what no rule settles goes to a model: Anthropic, through the claude CLI"
	}
	return "on, and what no rule settles goes to your program " + att.Exec
}

// describeGitHub says which GitHub notifications may be now.
func describeGitHub(att *config.Attention) string {
	if len(att.GitHub) == 0 {
		return "GitHub: no owners named, so no notification is Now."
	}
	return "GitHub: mentions, review requests and assignments in repositories of " + strings.Join(att.GitHub, ", ") + " are Now."
}
