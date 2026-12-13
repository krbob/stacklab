package hosts

import (
	"errors"
	"strings"
	"testing"
)

func TestMoveMappingAndPreserveUnmanaged(t *testing.T) {
	const s3 = "192.0.2.45 s3.example.org bucket.example.org # OVH"
	const before = "127.0.0.1 localhost\r\n# managed by cloud-init\r\n"
	const after = "\n::1 localhost ip6-loopback\n"
	f, err := Parse(before + s3 + "\n" + after)
	if err != nil || len(f.Movable) != 1 || f.Movable[0] != 3 {
		t.Fatalf("parse = %+v %v", f, err)
	}
	if _, err = f.Plan(Edit{Content: "203.0.113.1 BUCKET.EXAMPLE.ORG."}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, draft := range []string{"", s3 + "\n"} {
		next, err := f.Plan(Edit{Content: draft, Move: []int{3}}, nil)
		if err != nil || next.Current != before+after+begin+"\n"+s3+"\n"+end+"\n" {
			t.Fatalf("move = %q %v", next.Current, err)
		}
		same, err := next.Plan(Edit{Content: next.Managed}, nil)
		if err != nil || same.Current != next.Current {
			t.Fatal("not idempotent", err)
		}
		removed, err := next.Plan(Edit{}, nil)
		if err != nil || removed.Current != before+after {
			t.Fatal("remove", err)
		}
	}
}

func TestManagedValidation(t *testing.T) {
	for _, s := range []string{end, begin, begin + "\n" + begin + "\n" + end, begin + "\n" + end + "\n" + end, "\x00", strings.Repeat("a", MaxSize+1)} {
		if _, err := Parse(s); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted malformed file")
		}
	}
	f, _ := Parse("127.0.0.1 localhost\n" + begin + "\n10.0.0.1 old\n" + end + "\n# keep")
	for _, s := range []string{begin, "  " + end + " ", "127.1 abc", "fe80::1%eth0 abc", "::1 localhost", "::1", "10.0.0.1 a a", "10.0.0.1 A.\n10.0.0.2 a", "10.0.0.1 invalid..name", "1.2.3.4 -bad", "::1 alias\rline", "::1 a\x00"} {
		if _, err := f.Plan(Edit{Content: s}, nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, n := range []int{-1, 0, 1, 2, 3, 4, 5, 6} {
		if _, err := f.Plan(Edit{Move: []int{n}}, nil); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted protected line", n)
		}
	}
	next, err := f.Plan(Edit{Content: "2001:db8::1 new alias # ipv6"}, nil)
	if err != nil || next.Current != "127.0.0.1 localhost\n"+begin+"\n2001:db8::1 new alias # ipv6\n"+end+"\n# keep" {
		t.Fatalf("replace %q %v", next.Current, err)
	}
}
