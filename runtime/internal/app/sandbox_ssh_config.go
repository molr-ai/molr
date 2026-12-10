package app

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

type sshProfile struct {
	Alias, Host, User, Problem string
	Port                       int
	Identities                 []string
}
type sshCandidate struct{ File, Fingerprint, Revision string }
type sshPreview struct {
	Machine, Account string
	Hosts            []sshProfile
	Keys             []sshCandidate
}
type sshConfigLine struct {
	key    string
	values []string
}

// Tokenize data without invoking the system SSH client: even a configuration
// expansion by that client can run Match exec.
func sshWords(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	for _, c := range line {
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && word.Len() == 0:
			return words, nil
		case c == ' ' || c == '\t' || (c == '=' && len(words) == 0):
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
		default:
			word.WriteRune(c)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated SSH configuration quote")
	}
	if word.Len() > 0 {
		words = append(words, word.String())
	}
	return words, nil
}

func sshRelative(dir, name string) (string, bool) {
	name = filepath.FromSlash(name)
	if strings.HasPrefix(filepath.ToSlash(name), "~/.ssh/") {
		name = filepath.FromSlash(strings.TrimPrefix(filepath.ToSlash(name), "~/.ssh/"))
	}
	if filepath.IsAbs(name) {
		rel, e := filepath.Rel(dir, name)
		if e != nil {
			return "", false
		}
		name = rel
	}
	name = filepath.Clean(name)
	return filepath.ToSlash(name), filepath.IsLocal(name) && name != "." && !strings.ContainsAny(name, "\x00\r\n%$~")
}

func sshRead(root *os.Root, name string, secret bool, limit int64) ([]byte, os.FileInfo, error) {
	local, ok := sshRelative(root.Name(), name)
	if !ok {
		return nil, nil, fmt.Errorf("SSH file outside account directory")
	}
	info, err := root.Lstat(filepath.FromSlash(local))
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, nil, fmt.Errorf("expected a bounded regular SSH file")
	}
	f, err := root.Open(filepath.FromSlash(local))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(actual, info) {
		return nil, nil, fmt.Errorf("SSH file changed")
	}
	if secret && !privateSSHKey(f, actual) {
		return nil, nil, fmt.Errorf("SSH private key permissions are not private")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, nil, fmt.Errorf("SSH file too large")
	}
	return b, actual, err
}

func sshConfigLines(root *os.Root) ([]sshConfigLine, error) {
	var lines []sshConfigLine
	files := 0
	var parse func(string, int) error
	parse = func(name string, depth int) error {
		files++
		if depth > 12 || files > 128 {
			return fmt.Errorf("SSH Include nesting or file count exceeded")
		}
		b, _, err := sshRead(root, name, false, 256<<10)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(bytes.NewReader(b))
		for scanner.Scan() {
			words, err := sshWords(scanner.Text())
			if err != nil {
				return err
			}
			if len(words) < 2 {
				continue
			}
			key := strings.ToLower(words[0])
			if key != "include" {
				lines = append(lines, sshConfigLine{key, words[1:]})
				if len(lines) > 8192 {
					return fmt.Errorf("SSH configuration too large")
				}
				continue
			}
			for _, pattern := range words[1:] {
				local, ok := sshRelative(root.Name(), pattern)
				if !ok {
					return fmt.Errorf("SSH Include outside account directory")
				}
				entries, err := fs.Glob(root.FS(), local)
				if err != nil {
					return err
				}
				for _, entry := range entries {
					lines = append(lines, sshConfigLine{key: "<include>"})
					if err = parse(entry, depth+1); err != nil {
						return err
					}
					lines = append(lines, sshConfigLine{key: "</include>"})
				}
			}
		}
		return scanner.Err()
	}
	err := parse("config", 0)
	if os.IsNotExist(err) && files == 1 {
		return nil, nil
	}
	return lines, err
}

func sshMatch(patterns []string, host string) bool {
	match := false
	for _, p := range patterns {
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		yes, _ := path.Match(strings.ToLower(p), strings.ToLower(host))
		if yes && neg {
			return false
		}
		match = match || yes
	}
	return match
}

func sshKeyRevision(info os.FileInfo) string {
	return fmt.Sprintf("%d/%d/%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
}

func inspectSSHDirectory(dir, account string) (sshPreview, error) {
	machine, _ := os.Hostname()
	result := sshPreview{Machine: machine, Account: account, Hosts: []sshProfile{}, Keys: []sshCandidate{}}
	st, err := os.Lstat(dir)
	if err != nil {
		return result, err
	}
	if !st.IsDir() {
		return result, fmt.Errorf("SSH account directory must be a directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(st, opened) {
		return result, fmt.Errorf("SSH directory changed")
	}
	lines, err := sshConfigLines(root)
	if err != nil {
		return result, err
	}
	aliases := map[string]bool{}
	candidates := map[string]bool{}
	for _, l := range lines {
		if l.key == "host" {
			for _, v := range l.values {
				if !strings.ContainsAny(v, "*?![]") {
					aliases[v] = true
				}
			}
		}
	}
	if len(aliases) > 512 {
		return result, fmt.Errorf("too many SSH host aliases")
	}
	for alias := range aliases {
		p := sshProfile{Alias: alias, Identities: []string{}}
		active := true
		seenAlias := false
		var parents []bool
		for _, l := range lines {
			if l.key == "<include>" {
				enabled := active && (len(parents) == 0 || parents[len(parents)-1])
				parents = append(parents, enabled)
				continue
			}
			if l.key == "</include>" {
				active = parents[len(parents)-1]
				parents = parents[:len(parents)-1]
				continue
			}
			if len(parents) > 0 && !parents[len(parents)-1] {
				continue
			}
			if l.key == "host" {
				active = sshMatch(l.values, alias)
				for _, v := range l.values {
					if active && v == alias {
						seenAlias = true
					}
				}
				continue
			}
			if l.key == "match" {
				active = false
				p.Problem = "Match"
				continue
			}
			if !active {
				continue
			}
			value := l.values[0]
			switch l.key {
			case "hostname":
				if p.Host == "" {
					p.Host = value
				}
			case "user":
				if p.User == "" {
					p.User = value
				}
			case "port":
				if p.Port == 0 {
					n, e := strconv.Atoi(value)
					if e != nil || n < 1 || n > 65535 {
						p.Problem = "Port"
					} else {
						p.Port = n
					}
				}
			case "identityfile":
				if value == "none" {
					continue
				}
				file, ok := sshRelative(dir, value)
				if !ok {
					p.Problem = "IdentityFile"
					continue
				}
				p.Identities = append(p.Identities, file)
				candidates[file] = true
			case "proxycommand", "proxyjump", "hostkeyalias", "userknownhostsfile", "certificatefile", "canonicalizehostname":
				if !strings.EqualFold(value, "none") {
					p.Problem = l.key
				}
			}
		}
		if !seenAlias {
			continue
		}
		if p.Host == "" {
			p.Host = alias
		}
		if p.Port == 0 {
			p.Port = 22
		}
		if p.User == "" {
			p.User = account
		}
		result.Hosts = append(result.Hosts, p)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return result, err
	}
	for _, d := range entries {
		name := d.Name()
		if d.Type().IsRegular() && !strings.HasSuffix(name, ".pub") && !strings.HasPrefix(name, "known_hosts") && name != "config" && name != "authorized_keys" && name != "authorized_keys2" && !strings.HasPrefix(name, ".") {
			candidates[name] = true
		}
	}
	if len(candidates) > 1024 {
		return result, fmt.Errorf("too many SSH candidates")
	}
	for name := range candidates {
		info, err := root.Lstat(filepath.FromSlash(name))
		if err != nil || !info.Mode().IsRegular() || info.Size() > 48<<10 {
			continue
		}
		c := sshCandidate{File: name, Revision: sshKeyRevision(info)}
		b, _, err := sshRead(root, name+".pub", false, 16<<10)
		if err == nil {
			if k, _, _, _, err := ssh.ParseAuthorizedKey(b); err == nil {
				c.Fingerprint = ssh.FingerprintSHA256(k)
			}
		}
		c.Revision += ":" + c.Fingerprint
		result.Keys = append(result.Keys, c)
	}
	sort.Slice(result.Hosts, func(i, j int) bool { return result.Hosts[i].Alias < result.Hosts[j].Alias })
	sort.Slice(result.Keys, func(i, j int) bool { return result.Keys[i].File < result.Keys[j].File })
	return result, nil
}
