// Package hosts manages a delimited section of the server's hosts file.
package hosts

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"stacklab/internal/limitedio"
)

const (
	Path    = "/etc/hosts"
	Source  = "host/hosts"
	begin   = "# BEGIN STACKLAB"
	end     = "# END STACKLAB"
	MaxSize = 256 << 10
)

var (
	ErrConflict = errors.New("hosts or configuration changed on disk, reload and preview again")
	ErrInvalid  = errors.New("invalid hosts configuration")
	label       = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
)

type Edit struct {
	Content string `json:"content"`
	Move    []int  `json:"move"`
	Restore bool   `json:"restore"`
}

type File struct {
	Current     string `json:"current"`
	Managed     string `json:"managed"`
	Movable     []int  `json:"movable"`
	first, last int
}

func Hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func Read(path string) (File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, errors.New("expected a regular hosts file")
	}
	data, err := limitedio.ReadFile(path, MaxSize)
	if err != nil {
		return File{}, err
	}
	return Parse(string(data))
}

func Parse(raw string) (File, error) {
	if len(raw) > MaxSize || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return File{}, fmt.Errorf("%w: expected UTF-8 text up to 256 KiB", ErrInvalid)
	}
	f := File{Current: raw, Movable: []int{}}
	lines := strings.SplitAfter(raw, "\n")
	for i, line := range lines {
		n := i + 1
		switch strings.TrimSpace(line) {
		case begin:
			if f.first != 0 {
				return File{}, fmt.Errorf("%w: multiple start markers", ErrInvalid)
			}
			f.first = n
		case end:
			if f.first == 0 || f.last != 0 {
				return File{}, fmt.Errorf("%w: unexpected end marker", ErrInvalid)
			}
			f.last = n
			f.Managed = strings.Join(lines[f.first:i], "")
		default:
			if f.first != 0 && f.last == 0 {
				continue
			}
			fields := mapping(line)
			if len(fields) >= 2 && validEntry(fields) == nil {
				ip, _ := netip.ParseAddr(fields[0])
				if ip.Unmap().IsGlobalUnicast() {
					f.Movable = append(f.Movable, n)
				}
			}
		}
	}
	if f.first != 0 && f.last == 0 {
		return File{}, fmt.Errorf("%w: missing end marker", ErrInvalid)
	}
	return f, nil
}

func mapping(line string) []string {
	text, _, _ := strings.Cut(line, "#")
	return strings.Fields(text)
}

func nameKey(s string) string { return strings.ToLower(strings.TrimSuffix(s, ".")) }

func validEntry(fields []string) error {
	if len(fields) < 2 {
		return errors.New("expected an IP address and at least one hostname")
	}
	if addr, err := netip.ParseAddr(fields[0]); err != nil || addr.Zone() != "" {
		return errors.New("invalid IPv4 or IPv6 address")
	}
	for _, name := range fields[1:] {
		key := nameKey(name)
		if key == "localhost" || strings.HasSuffix(key, ".localhost") || key == "ip6-localhost" || key == "ip6-loopback" {
			return errors.New("keep localhost entries outside the managed section")
		}
		if len(key) > 253 {
			return errors.New("hostname too long")
		}
		for _, part := range strings.Split(strings.TrimSuffix(name, "."), ".") {
			if !label.MatchString(part) {
				return errors.New("invalid hostname or alias")
			}
		}
	}
	return nil
}

func validate(content string, names map[string]bool) error {
	for i, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == begin || trimmed == end || strings.ContainsAny(line, "\r\x00") {
			return fmt.Errorf("%w: reserved marker or control character on line %d", ErrInvalid, i+1)
		}
		fields := mapping(line)
		if len(fields) == 0 {
			continue
		}
		if err := validEntry(fields); err != nil {
			return fmt.Errorf("%w: line %d: %v", ErrInvalid, i+1, err)
		}
		for _, name := range fields[1:] {
			key := nameKey(name)
			if names[key] {
				return fmt.Errorf("%w: %s on line %d already occurs in /etc/hosts or this draft", ErrInvalid, name, i+1)
			}
			names[key] = true
		}
	}
	return nil
}

func terminated(text string) string {
	if text != "" && !strings.HasSuffix(text, "\n") {
		return text + "\n"
	}
	return text
}

// Plan moves only explicitly selected, unchanged mappings. The privileged helper
// recomputes this plan from its own file and private backup.
func (f File) Plan(edit Edit, previous *string) (File, error) {
	if edit.Restore {
		if previous == nil || len(edit.Move) > 0 || edit.Content != "" {
			return File{}, ErrConflict
		}
		return Parse(*previous)
	}
	if len(edit.Content) > MaxSize || !utf8.ValidString(edit.Content) {
		return File{}, ErrInvalid
	}
	lines := strings.SplitAfter(f.Current, "\n")
	eligible := map[int]bool{}
	for _, n := range f.Movable {
		eligible[n] = true
	}
	move := map[int]bool{}
	for _, n := range edit.Move {
		if !eligible[n] || move[n] {
			return File{}, fmt.Errorf("%w: cannot move line %d", ErrInvalid, n)
		}
		move[n] = true
	}
	var before, after, block strings.Builder
	content := terminated(strings.ReplaceAll(edit.Content, "\r\n", "\n"))
	block.WriteString(content)
	present := map[string]bool{}
	for _, line := range strings.Split(content, "\n") {
		present[line] = true
	}
	names := map[string]bool{}
	for i, line := range lines {
		n := i + 1
		if n >= f.first && n <= f.last {
			continue
		}
		if move[n] {
			entry := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			if !present[entry] {
				block.WriteString(entry + "\n")
				present[entry] = true
			}
			continue
		}
		fields := mapping(line)
		if len(fields) > 1 {
			for _, name := range fields[1:] {
				names[nameKey(name)] = true
			}
		}
		if f.last > 0 && n > f.last {
			after.WriteString(line)
		} else {
			before.WriteString(line)
		}
	}
	if err := validate(block.String(), names); err != nil {
		return File{}, err
	}
	result := before.String()
	if block.Len() > 0 {
		result = terminated(result) + begin + "\n" + block.String() + end + "\n"
	}
	return Parse(result + after.String())
}
