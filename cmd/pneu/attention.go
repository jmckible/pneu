package main

// pneu account attention: turns verdicts on or off for an account
// (docs/attention.md "Turning it on"). Server only: the verdicts, and the
// mail they read, are the server's.

import (
	"flag"
	"fmt"
	"os"

	"github.com/jmckible/pneu/internal/config"
)

func accountAttention(args []string) error {
	fs := flag.NewFlagSet("pneu account attention", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file (default ~/.config/pneu/config.json)")
	model := fs.String("model", "", "judge what no rule settles with a model: claude")
	execPath := fs.String("exec", "", "judge what no rule settles with your own program, an absolute path")
	off := fs.Bool("off", false, "turn attention off")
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
	for _, given := range []bool{*model != "", *execPath != "", *off} {
		if given {
			set++
		}
	}
	if set > 1 {
		return usageError{"at most one of --model, --exec and --off"}
	}
	att := &config.Attention{}
	switch {
	case *off:
		att = nil
	case *model != "":
		if *model != config.ModelClaude {
			return usageError{fmt.Sprintf("unknown --model %q: the one model is %s (--exec takes your own program)", *model, config.ModelClaude)}
		}
		att.Model = config.ModelClaude
	case *execPath != "":
		att.Model, att.Exec = config.ModelExec, *execPath
		if err := config.ValidAttention(*att); err != nil {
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
	return doAttention(cfgPath, name, att, termOut{})
}

// doAttention writes the account's attention block (nil: off) to the
// config, as pneu account add writes it.
func doAttention(cfgPath, name string, att *config.Attention, o acctOut) error {
	raw, err := config.ReadRaw(cfgPath)
	if err != nil {
		return err
	}
	if raw.Server != nil {
		return fmt.Errorf("this machine is a client of %s: accounts live on the server", raw.Server.SSH)
	}
	i := -1
	for j, a := range raw.Accounts {
		if a.Name == name {
			i = j
		}
	}
	if i < 0 {
		return fmt.Errorf("no account %q in %s: run `pneu account add` first", name, cfgPath)
	}
	if att != nil {
		if err := config.ValidAttention(*att); err != nil {
			return err
		}
	}
	cur := raw.Accounts[i].Attention
	if (cur == nil) == (att == nil) && (cur == nil || *cur == *att) {
		o.say("Attention for %s is already %s; nothing changed.", name, describeAttention(att))
		return nil
	}
	raw.Accounts[i].Attention = att
	if err := config.Write(cfgPath, raw); err != nil {
		return err
	}
	o.say("Attention for %s: %s.", name, describeAttention(att))
	o.say("pneu reads this when it starts: systemctl --user restart pneu.service")
	return nil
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
