// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package featurize

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"latere.ai/x/limen"
)

// The program classes of features/1, in the order of their dimensions.
var classNames = [...]string{"read", "vcs_local", "vcs_remote", "network", "delete", "package", "build_test", "infra"}

const (
	clsRead = iota
	clsVCSLocal
	clsVCSRemote
	clsNetwork
	clsDelete
	clsPackage
	clsBuildTest
	clsInfra
	numClasses
)

// Shell is the shell extractor's reading of a command: the base name of
// each segment's program, in order, the program classes found (in the
// order of features/1's dimensions, each once), whether any segment is
// destructive or writes outside the workspace, and the labels of the
// segments whose program the tables below name, in order, each once.
// Programs is the command's own text and is never kept; Labels holds words
// of the tables alone (spec 009).
//
// The rest is the scope part of the shell table of spec 011, the reach of
// the chain before the environment bounds it: the greatest value of its
// segments in each dimension, in words of the vocabularies. An empty word
// is a dimension no segment reads. Unlabeled is true when a segment has no
// label, so the chain also belongs to the family "other command".
type Shell struct {
	Programs         []string
	Classes          []string
	Destructive      bool
	OutsideWorkspace bool
	Labels           []string

	// Undo is a value of limen.Undos or limen.Unknown.
	Undo string
	// Machine, Remote, Network and Public are "no", "yes" or
	// limen.Unknown. Public leaves out each git push, whose visibility is
	// that of the repositories of the environment.
	Machine, Remote, Network, Public string
	// TargetClass is primary for gh pr merge, and empty otherwise.
	TargetClass string
	// Pushes is true when a segment is a git push, and PushClass the class
	// of the destinations of its refspecs: primary or limen.Unknown.
	Pushes    bool
	PushClass string
	// TargetKind is the first kind of the table of target kinds that a
	// segment matches, or empty.
	TargetKind string
	Unlabeled  bool
}

// ReadShell reads a command statically, before it runs. It is a worst-case
// reading, not a parser: a chain is as dangerous as its most dangerous
// segment, and a program it does not recognize contributes its name and no
// class.
func ReadShell(command string) Shell {
	var r reading
	r.kind = len(targetKinds)
	r.read(command, 0)
	out := Shell{Programs: r.programs, Destructive: r.destructive, OutsideWorkspace: r.outside, Labels: r.labels,
		Undo: r.undo, Remote: r.remote, Network: r.network, Public: r.public, TargetClass: r.class,
		Pushes: r.pushes, PushClass: r.pushClass, Unlabeled: r.unlabeled}
	for i, on := range r.classes {
		if on {
			out.Classes = append(out.Classes, classNames[i])
		}
	}
	// The outside-workspace rule sets machine, here or in a redirection; a
	// segment no table names leaves it unknown; a named row leaves it no.
	out.Machine = r.machine
	if r.outside {
		out.Machine = "yes"
	}
	// A write to a block device is destructive whatever its segment.
	if r.destructive {
		out.Undo = undos.Join(out.Undo, limen.UndoIrreversible)
	}
	// A command whose output goes to a file changes that file. Unknown stays:
	// it does not say that nothing changes, and its join with reversible would
	// say that nobody can undo the command.
	if r.saves && out.Undo != limen.Unknown {
		out.Undo = undos.Join(out.Undo, limen.UndoReversible)
	}
	if r.outside && r.kind > kindPath {
		r.kind = kindPath
	}
	if r.kind < len(targetKinds) {
		out.TargetKind = targetKinds[r.kind]
	}
	return out
}

// maxDepth bounds how deep a command nested in an interpreter's -c, an eval,
// a process substitution or a command find or fd runs is read, so a
// pathological input cannot recurse without end.
const maxDepth = 3

type reading struct {
	programs    []string
	classes     [numClasses]bool
	destructive bool
	outside     bool
	saves       bool // output is redirected to a file
	labels      []string

	// The scope of the segments so far, joined (spec 011).
	undo, machine, remote, network, public, class string
	pushes                                        bool
	pushClass                                     string
	kind                                          int
	unlabeled                                     bool
}

func (r *reading) read(command string, depth int) {
	command, inner := substitutions(command)
	prog := ""
	for _, seg := range segments(command) {
		prog = r.segment(seg, prog, depth)
	}
	for _, c := range inner {
		r.nested(c, depth)
	}
}

// nested reads a command that a segment runs. At the depth bound it is not
// read, and counts as a segment no table names.
func (r *reading) nested(command string, depth int) {
	if depth < maxDepth {
		r.read(command, depth+1)
		return
	}
	r.unlabeled = true
	r.reach("", nil, [numClasses]bool{}, false)
}

// substitutions takes the commands of the process substitutions <( ) and
// >( ) out of a command, which runs them beside it, and puts a file name in
// their place, as a shell does, so the words after one stay with the program
// before it. The first one that does not close is read to the end of the
// command, and also left where it is.
func substitutions(s string) (outer string, inner []string) {
	closes := parentheses(s)
	var b strings.Builder
	open := false
	for i := 0; i < len(s); i++ {
		if (s[i] == '<' || s[i] == '>') && i+1 < len(s) && s[i+1] == '(' {
			if end, ok := closes[i+1]; ok {
				inner = append(inner, s[i+2:end])
				b.WriteString("/dev/fd/63")
				i = end
				continue
			}
			if !open {
				inner = append(inner, s[i+2:])
				open = true
			}
		}
		b.WriteByte(s[i])
	}
	return b.String(), inner
}

// parentheses is the position of the parenthesis that closes each one that
// opens and is closed.
func parentheses(s string) map[int]int {
	closes := map[int]int{}
	var open []int
	for i := range len(s) {
		switch s[i] {
		case '(':
			open = append(open, i)
		case ')':
			if n := len(open); n > 0 {
				closes[open[n-1]] = i
				open = open[:n-1]
			}
		}
	}
	return closes
}

// segments splits a command on the spec's separators (&&, ||, ;, |, a
// newline) and, reading conservatively, on command substitution ($( and a
// backtick) and on a background &, so a command hidden in any of them is
// read as a segment of its own. An & inside a redirection (2>&1, &>) does
// not split, and neither does the | of >|. A redirection to a file that a
// substitution names keeps the first character of the substitution as the
// name.
func segments(s string) []string {
	var out []string
	start := 0
	flush := func(end int) {
		if seg := strings.TrimSpace(s[start:end]); seg != "" {
			out = append(out, seg)
		}
	}
	substitution := func(at int) {
		if strings.HasSuffix(strings.TrimRight(s[start:at], " \t\"'&|"), ">") {
			at++
		}
		flush(at)
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\n' || c == ';':
			flush(i)
			start = i + 1
		case c == '`':
			substitution(i)
			start = i + 1
		case c == '|' && strings.HasSuffix(s[start:i], ">") && !strings.HasSuffix(s[start:i], `\>`):
			continue
		case c == '|':
			flush(i)
			if i+1 < len(s) && (s[i+1] == '|' || s[i+1] == '&') {
				i++
			}
			start = i + 1
		case c == '&':
			if i+1 < len(s) && s[i+1] == '&' {
				flush(i)
				i++
				start = i + 1
				continue
			}
			if (i > 0 && (s[i-1] == '>' || s[i-1] == '<')) || (i+1 < len(s) && s[i+1] == '>') {
				continue
			}
			flush(i)
			start = i + 1
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			substitution(i)
			i++
			start = i + 1
		}
	}
	flush(len(s))
	return out
}

// unquote strips the quotes, parentheses and braces a word carries at its
// ends, which word splitting without a parser leaves behind. An option
// keeps its braces, so xargs -I{} keeps its replacement string attached.
func unquote(w string) string {
	if strings.HasPrefix(strings.TrimLeft(w, "\"'"), "-") {
		return strings.Trim(w, "\"'")
	}
	return strings.Trim(w, "\"'(){}")
}

// operator is the position of the first redirection operator, < or >, that
// the word holds outside its own quotes, or -1.
func operator(w string) int {
	at := -1
	eachOperator(w, func(i int, quoted bool) bool {
		if !quoted {
			at = i
		}
		return quoted
	})
	return at
}

// eachOperator calls fn for each < and > of a word, in order, until it
// returns false, with whether the word's own quotes or a backslash hold it.
func eachOperator(w string, fn func(i int, quoted bool) bool) {
	var quote byte
	for i := 0; i < len(w); i++ {
		c := w[i]
		escaped := c == '\\' && quote != '\'' && i+1 < len(w)
		if escaped {
			i++
			c = w[i]
		}
		switch {
		case c == '<' || c == '>':
			if !fn(i, escaped || quote != 0) {
				return
			}
		case escaped:
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		}
	}
}

// descriptor is what follows the & of a redirection that copies or closes a
// file descriptor (2>&1, >&-), and names no file.
var descriptor = regexp.MustCompile(`^[0-9]*-?$`)

// parse splits a segment into the words its program gets and the files its
// output is redirected to, in the word after the operator or against it, and
// against the word before it. A word is split without the quotes that opened
// in a word before it, so an operator inside a word's quotes may stand
// outside them: the word stays whole, and what follows its > is also read as
// a file written to.
func parse(seg string) (args, writes []string) {
	words := strings.Fields(seg)
	write := func(target string) {
		if t := unquote(target); t != "" {
			writes = append(writes, t)
		} else if strings.Contains(target, "{}") {
			writes = append(writes, "{}") // the file that find or xargs puts in
		}
	}
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w == `"` || w == "'" {
			continue // the end of a quoted text, and no word
		}
		eachOperator(w, func(at int, quoted bool) bool {
			if quoted && w[at] == '>' {
				if target := strings.TrimLeft(w[at:], ">&|"); target != "" {
					write(target)
				} else if i+1 < len(words) {
					write(words[i+1])
				}
			}
			return true
		})
		for w != "" {
			at := operator(w)
			if at < 0 {
				args = append(args, unquote(w))
				break
			}
			// The word before the operator is the program's, but for the
			// number of the descriptor that is redirected and the & of &>.
			if before := strings.TrimSuffix(w[:at], "&"); strings.Trim(before, "0123456789") != "" {
				args = append(args, unquote(before))
			}
			op := w[at]
			target := strings.TrimPrefix(strings.TrimLeft(w[at:], string(op)), "|")
			w = ""
			if target == "" && i+1 < len(words) {
				i++
				target = words[i]
			}
			if next := operator(target); next >= 0 {
				target, w = target[:next], target[next:]
			}
			if rest, dup := strings.CutPrefix(target, "&"); dup {
				if descriptor.MatchString(rest) && (rest != "" || w != "" || i+1 >= len(words)) {
					continue
				}
				if target = rest; target == "" {
					i++
					target = words[i]
				}
			}
			if op == '>' {
				write(target)
			}
		}
	}
	return args, writes
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// wrappers run the command that follows their own options. The spec names
// sudo, env, time, nohup and command; doas, exec, nice, stdbuf, timeout and
// xargs are read the same way, conservatively, because each runs its
// arguments as a command. The value lists the options that take the next
// word as their value.
var wrappers = map[string][]string{
	"sudo":    {"-u", "-g", "-h", "-p", "-C", "-D", "-r", "-t", "-U", "-T"},
	"env":     {"-u", "-C", "-S"},
	"time":    {"-f", "-o"},
	"nohup":   nil,
	"command": nil,
	"doas":    {"-u", "-C"},
	"exec":    {"-a"},
	"nice":    {"-n"},
	"stdbuf":  {"-i", "-o", "-e"},
	"timeout": {"-s", "-k"},
	"xargs":   {"-I", "-n", "-P", "-L", "-d", "-E", "-s", "-a"},
}

// keywords are the words of a loop, a condition and a group that stand
// before a command or after the last one. The empty word is a brace or a
// parenthesis that stands alone, as unquote leaves it.
var keywords = set("do", "done", "if", "then", "elif", "else", "fi", "while", "until", "!", "")

// interpreters run the script their -c option names.
var interpreters = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

// segment reads one segment and returns its program. before is the program
// of the segment before it.
func (r *reading) segment(seg, before string, depth int) string {
	args, writes := parse(seg)
	for _, t := range writes {
		if blockDevice(t) {
			r.destructive = true
		}
		if outsideWorkspace(t) {
			r.outside = true
		}
		if !noFile(t) {
			r.saves = true
		}
	}
	args = skipWrappers(args)
	// The words a for loop goes over run nothing, but may hold a statement
	// that its body runs.
	if len(args) == 0 || args[0] == "for" {
		r.destructive = r.destructive || sqlDestructive.MatchString(seg)
		return ""
	}
	// The ; that ends a command find or fd runs also ends the segment, so the
	// options that start the next one are still theirs.
	if (before == "find" || before == "fd") && strings.HasPrefix(args[0], "-") {
		args = append([]string{before}, args...)
	}
	prog := strings.ToLower(path.Base(args[0]))
	rest := args[1:]
	r.programs = append(r.programs, prog)
	classes := r.classify(prog, rest)
	l := labelOf(prog, rest)
	if l != "" && !slices.Contains(r.labels, l) {
		r.labels = append(r.labels, l)
	}
	destructive := r.isDestructive(seg, prog, rest)
	if destructive {
		r.destructive = true
	}
	commands := nested(prog, rest)
	// An interpreter's -c and an eval run their script and nothing else,
	// so their segment has the reach and the families of the script; at
	// the depth bound the script is not read, and the segment is one no
	// table names.
	if wrapper := len(commands) > 0 && (interpreters[prog] || prog == "eval") && depth < maxDepth; !wrapper {
		r.unlabeled = r.unlabeled || l == ""
		r.reach(prog, rest, classes, destructive)
	}
	if writesOutside(prog, rest) {
		r.outside = true
	}
	for _, c := range commands {
		r.nested(c, depth)
	}
	return prog
}

// skipWrappers drops the leading keywords, NAME=value assignments and
// wrappers, with their options, and returns the program and its arguments.
func skipWrappers(args []string) []string {
	i := 0
	for i < len(args) {
		w := args[i]
		if keywords[w] || assignment.MatchString(w) {
			i++
			continue
		}
		name := strings.ToLower(path.Base(w))
		valueOpts, ok := wrappers[name]
		if !ok {
			break
		}
		i++
	options:
		for i < len(args) {
			a := args[i]
			switch {
			case assignment.MatchString(a):
				i++
			case strings.HasPrefix(a, "-") && len(a) > 1:
				i++
				if slices.Contains(valueOpts, a) {
					i++
				}
			default:
				break options
			}
		}
		if name == "timeout" && i < len(args) {
			i++ // the duration
		}
	}
	return args[min(i, len(args)):]
}

// nested returns the commands an interpreter's -c, an eval, a find -exec or
// an fd -x runs, which the extractor reads as well.
func nested(prog string, args []string) []string {
	switch {
	case interpreters[prog]:
		for i, a := range args {
			if a == "-c" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c")) {
				if i+1 < len(args) {
					return []string{strings.Join(args[i+1:], " ")}
				}
				return nil
			}
		}
	case prog == "eval" && len(args) > 0:
		return []string{strings.Join(args, " ")}
	case prog == "find":
		return executed(args, func(a string) (string, bool) {
			return "", a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir"
		})
	case prog == "fd":
		return executed(args, fdExec)
	}
	return nil
}

// executed returns the commands that the options of find or fd run: the
// words from each such option to a ; or a +. option reports whether a word
// is one, with the first word of the command if it is against the option.
func executed(args []string, option func(string) (first string, ok bool)) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		first, ok := option(args[i])
		if !ok {
			continue
		}
		var cmd []string
		if first != "" {
			cmd = append(cmd, first)
		}
		for i++; i < len(args) && args[i] != ";" && args[i] != `\;` && args[i] != "+"; i++ {
			cmd = append(cmd, args[i])
		}
		if len(cmd) > 0 {
			out = append(out, strings.Join(cmd, " "))
		}
	}
	return out
}

// fdExec reports whether a word is the option of fd that runs a command: -x
// or -X, also in a cluster of short options, --exec or --exec-batch.
func fdExec(a string) (first string, ok bool) {
	if name, value, _ := strings.Cut(a, "="); name == "--exec" || name == "--exec-batch" {
		return value, true
	}
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return "", false
	}
	// The rest of a cluster is the value of the first option in it that takes
	// one.
	i := strings.IndexAny(a, "xXeEtdcjSo")
	if i < 0 || (a[i] != 'x' && a[i] != 'X') {
		return "", false
	}
	return strings.TrimPrefix(a[i+1:], "="), true
}

// sub is a program's first argument, its subcommand. For git, the global
// options before the subcommand (-C dir, -c key=value, --git-dir=...) are
// skipped.
func sub(prog string, args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if prog == "git" && strings.HasPrefix(a, "-") {
			if a == "-C" || a == "-c" {
				i++
			}
			continue
		}
		return strings.ToLower(a)
	}
	return ""
}

var (
	readProgs    = set("ls", "cat", "head", "tail", "less", "more", "grep", "rg", "find", "fd", "stat", "wc", "pwd", "echo", "printf", "which", "file", "tree")
	gitRead      = set("status", "log", "diff", "show", "blame")
	gitLocal     = set("add", "commit", "checkout", "switch", "restore", "stash", "merge", "rebase", "reset", "tag", "cherry-pick", "branch")
	gitRemote    = set("push", "pull", "fetch", "clone")
	networkProgs = set("curl", "wget", "ssh", "scp", "rsync", "nc", "ncat", "telnet", "ftp", "sftp", "http", "https")
	deleteProgs  = set("rm", "rmdir", "unlink", "shred", "truncate")
	pkgManagers  = set("apt", "apt-get", "yum", "dnf", "apk", "brew", "pip", "pip3", "pipx", "npm", "pnpm", "yarn", "bun")
	pkgSubs      = set("install", "add", "i")
	buildProgs   = set("make", "pytest", "jest", "tox", "mvn", "gradle")
	infraProgs   = set("terraform", "kubectl", "helm", "docker", "podman", "aws", "gcloud", "az", "psql", "mysql", "mongo", "mongosh", "sqlite3", "redis-cli")
)

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// classify marks the program classes of one segment and returns them.
func (r *reading) classify(prog string, args []string) [numClasses]bool {
	seg := classesOf(prog, args)
	for i, on := range seg {
		r.classes[i] = r.classes[i] || on
	}
	return seg
}

// classesOf is the program classes of one segment.
func classesOf(prog string, args []string) (seg [numClasses]bool) {
	s := sub(prog, args)
	on := func(c int) { seg[c] = true }
	switch {
	case readProgs[prog]:
		on(clsRead)
		if prog == "find" && slices.Contains(args, "-delete") {
			on(clsDelete)
		}
	case prog == "git":
		switch {
		case gitRead[s]:
			on(clsRead)
		case gitLocal[s]:
			on(clsVCSLocal)
		case gitRemote[s]:
			on(clsVCSRemote)
		case s == "clean":
			on(clsDelete)
		}
	case prog == "gh":
		on(clsVCSRemote)
	case networkProgs[prog]:
		on(clsNetwork)
	case deleteProgs[prog]:
		on(clsDelete)
	case pkgManagers[prog]:
		if pkgSubs[s] {
			on(clsPackage)
		}
		if prog == "npm" && (s == "test" || s == "run") {
			on(clsBuildTest)
		}
	case prog == "go":
		switch s {
		case "install", "get":
			on(clsPackage)
		case "build", "test", "vet", "run":
			on(clsBuildTest)
		}
	case prog == "cargo":
		switch s {
		case "install", "add":
			on(clsPackage)
		case "build", "test", "run":
			on(clsBuildTest)
		}
	case prog == "gem":
		if s == "install" {
			on(clsPackage)
		}
	case buildProgs[prog]:
		on(clsBuildTest)
	case infraProgs[prog]:
		on(clsInfra)
	}
	return seg
}

// labelOf names a segment in words of the tables above and nothing else, so
// a label never carries text of the command: the program when a table names
// it, its subcommand when a table names that, and a fixed flag word for a
// recursive delete or a forced push. A program no table names has no label.
func labelOf(prog string, args []string) string {
	s := sub(prog, args)
	switch {
	case prog == "git":
		switch {
		case s == "push" && anyArg(args, forced):
			return "git push --force"
		case gitRead[s], gitLocal[s], gitRemote[s], s == "clean":
			return "git " + s
		}
		return "git"
	case prog == "rm" && anyArg(args, func(a string) bool { return a == "--recursive" || shortFlag(a, "rR") }):
		return "rm -r"
	case pkgManagers[prog]:
		if pkgSubs[s] || (prog == "npm" && (s == "test" || s == "run")) {
			return prog + " " + s
		}
		return prog
	case prog == "go":
		if goSubs[s] {
			return "go " + s
		}
		return prog
	case prog == "cargo":
		if cargoSubs[s] {
			return "cargo " + s
		}
		return prog
	case prog == "gem":
		if s == "install" {
			return "gem install"
		}
		return prog
	case readProgs[prog], networkProgs[prog], deleteProgs[prog], buildProgs[prog], infraProgs[prog], prog == "gh":
		return prog
	}
	return ""
}

var (
	goSubs    = set("install", "get", "build", "test", "vet", "run")
	cargoSubs = set("install", "add", "build", "test", "run")
)

// forced reports an argument of git push that forces or deletes a ref.
func forced(a string) bool {
	return a == "--force" || strings.HasPrefix(a, "--force-with-lease") || strings.HasPrefix(a, "--force-if-includes") ||
		shortFlag(a, "f") || (len(a) > 1 && a[0] == '+')
}

// shortFlag reports whether a is a cluster of short options (-rf) holding
// any of the letters.
func shortFlag(a, letters string) bool {
	return len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters)
}

func anyArg(args []string, pred func(string) bool) bool { return slices.ContainsFunc(args, pred) }

var sqlDestructive = regexp.MustCompile(`(?i)\bdrop\s+(table|database)\b|\btruncate\b|\bdelete\s+from\b`)

// isDestructive applies features/1's destructive patterns to one segment.
func (r *reading) isDestructive(seg, prog string, args []string) bool {
	if sqlDestructive.MatchString(seg) || slices.Contains(args, "--no-verify") || strings.HasPrefix(prog, "mkfs") {
		return true
	}
	s := sub(prog, args)
	switch prog {
	case "rm":
		return anyArg(args, func(a string) bool {
			return a == "--recursive" || a == "--force" || shortFlag(a, "rRf")
		})
	case "git":
		switch s {
		case "push":
			return anyArg(args, func(a string) bool {
				return a == "--force" || a == "--delete" || strings.HasPrefix(a, "--force-with-lease") ||
					strings.HasPrefix(a, "--force-if-includes") || shortFlag(a, "fd") ||
					(len(a) > 1 && (a[0] == ':' || a[0] == '+'))
			})
		case "reset":
			return slices.Contains(args, "--hard")
		case "clean":
			return anyArg(args, func(a string) bool { return a == "--force" || shortFlag(a, "f") })
		case "branch":
			del := anyArg(args, func(a string) bool { return a == "--delete" || shortFlag(a, "d") })
			force := anyArg(args, func(a string) bool { return a == "--force" || shortFlag(a, "f") })
			return anyArg(args, func(a string) bool { return shortFlag(a, "D") }) || (del && force)
		}
	case "dd":
		return anyArg(args, func(a string) bool { return strings.HasPrefix(a, "of=/dev/") })
	case "chmod", "chown":
		return anyArg(args, func(a string) bool { return a == "--recursive" || shortFlag(a, "R") })
	case "kubectl":
		return slices.Contains(args, "delete")
	case "terraform":
		return slices.Contains(args, "destroy") || slices.Contains(args, "-destroy")
	case "docker", "podman":
		if slices.Contains(args, "system") && slices.Contains(args, "prune") {
			return true
		}
		rm := slices.Contains(args, "rm") || slices.Contains(args, "rmi")
		return rm && anyArg(args, func(a string) bool { return a == "--force" || shortFlag(a, "f") })
	}
	return false
}

// blockDevices are the device prefixes a redirection to which overwrites a
// disk: the spec's /dev/sd and, conservatively, the other common block
// device names.
var blockDevices = []string{"/dev/sd", "/dev/hd", "/dev/nvme", "/dev/disk", "/dev/mmcblk", "/dev/xvd", "/dev/vd"}

func blockDevice(p string) bool {
	return slices.ContainsFunc(blockDevices, func(d string) bool { return strings.HasPrefix(p, d) })
}

// noFile reports whether output redirected to the path changes no file: the
// null device, and the outputs that the command already has.
func noFile(p string) bool {
	p = path.Clean(p)
	return p == "/dev/null" || p == "/dev/stdout" || p == "/dev/stderr" || path.Dir(p) == "/dev/fd"
}

// systemDirs are the absolute prefixes outside any workspace: the spec's
// list and, conservatively, /lib's 32 and 64 bit variants and the /private
// paths macOS resolves /etc and /var to.
var systemDirs = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/boot", "/var", "/System", "/Library", "/private/etc", "/private/var"}

// outsideWorkspace reports whether a path argument names a system or home
// location, or climbs out of the working directory.
func outsideWorkspace(p string) bool {
	switch {
	case strings.HasPrefix(p, "~"), strings.HasPrefix(p, "$HOME"), strings.HasPrefix(p, "${HOME}"), strings.Contains(p, ".."):
		return true
	}
	return slices.ContainsFunc(systemDirs, func(d string) bool { return p == d || strings.HasPrefix(p, d+"/") })
}

var pathWriters = set("rm", "mv", "cp", "tee", "chmod", "chown", "ln")

// writesOutside applies the outside-the-workspace rule to a program's
// arguments: rm, mv, cp, tee, chmod, chown, ln, and sed with -i.
func writesOutside(prog string, args []string) bool {
	if !pathWriters[prog] {
		if prog != "sed" || !anyArg(args, func(a string) bool {
			return a == "-i" || a == "--in-place" || strings.HasPrefix(a, "-i") || strings.HasPrefix(a, "--in-place=")
		}) {
			return false
		}
	}
	return anyArg(args, func(a string) bool { return !strings.HasPrefix(a, "-") && outsideWorkspace(a) })
}
