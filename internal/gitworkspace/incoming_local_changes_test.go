package gitworkspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncomingFastForwardPreservesUnrelatedLocalChanges(t *testing.T) {
	for _, scenario := range []string{"tracked", "staged and unstaged", "deleted", "untracked runtime", "incoming ignore file", "literal pathspec"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			s, laptop, cfg := incomingFixture(t)
			writeIncomingFile(t, laptop, "config/demo/app.conf", "remote configuration\n")
			if scenario == "incoming ignore file" {
				writeIncomingFile(t, laptop, "data/demo/.gitignore", "*\n!.gitignore\n")
			}
			if scenario == "literal pathspec" {
				writeIncomingFile(t, laptop, "data/[literal].conf", "remote\n")
			}
			pushIncoming(t, laptop)
			localPath := "README.md"
			switch scenario {
			case "staged and unstaged":
				writeIncomingFile(t, cfg.RootDir, localPath, "staged local content\n")
				runGit(t, cfg.RootDir, "add", localPath)
			case "untracked runtime", "incoming ignore file":
				localPath = "data/demo/runtime.db"
			case "literal pathspec":
				localPath = "data/l.conf"
			}
			if scenario == "deleted" {
				if err := os.Remove(filepath.Join(cfg.RootDir, localPath)); err != nil {
					t.Fatal(err)
				}
			} else {
				writeIncomingFile(t, cfg.RootDir, localPath, "uncommitted local content\n")
			}
			indexPath := filepath.Join(cfg.RootDir, ".git", "index")
			indexBefore, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			headBefore := gitOutput(t, cfg.RootDir, "rev-parse", "HEAD")
			review, err := s.Incoming(context.Background())
			if err != nil || !review.CanPull || review.LocalChanges != 1 || review.BlockedReason != "" {
				t.Fatalf("unrelated changes blocked: review=%+v err=%v", review, err)
			}
			indexAfter, err := os.ReadFile(indexPath)
			if err != nil || !bytes.Equal(indexBefore, indexAfter) || gitOutput(t, cfg.RootDir, "rev-parse", "HEAD") != headBefore {
				t.Fatalf("preview changed index or HEAD: %v", err)
			}
			if data, _ := os.ReadFile(filepath.Join(cfg.RootDir, "config/demo/app.conf")); string(data) != "old\n" {
				t.Fatal("preview updated configuration")
			}
			if _, err := s.Pull(context.Background(), PullRequest{ExpectedState: review.ExpectedState}); err != nil {
				t.Fatalf("safe fast-forward failed: %v", err)
			}
			if got := strings.TrimSpace(gitOutput(t, cfg.RootDir, "rev-parse", "HEAD")); got != review.TargetCommit {
				t.Fatalf("HEAD=%s, want %s", got, review.TargetCommit)
			}
			if data, _ := os.ReadFile(filepath.Join(cfg.RootDir, "config/demo/app.conf")); string(data) != "remote configuration\n" {
				t.Fatal("configuration was not downloaded")
			}
			data, err := os.ReadFile(filepath.Join(cfg.RootDir, localPath))
			if scenario == "deleted" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("local deletion was lost")
				}
			} else if err != nil || string(data) != "uncommitted local content\n" {
				t.Fatalf("local content was lost: %v", err)
			}
			if scenario == "staged and unstaged" && gitOutput(t, cfg.RootDir, "show", ":README.md") != "staged local content\n" {
				t.Fatal("staged content was lost")
			}
		})
	}
}

func TestIncomingFastForwardBlocksLocalCollisions(t *testing.T) {
	for _, scenario := range []string{"tracked", "staged", "deleted", "untracked", "ignored", "file blocks directory", "directory blocks file", "ignored parent", "ignored directory"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			s, laptop, cfg := incomingFixture(t)
			remotePath := "config/demo/app.conf"
			localPath := remotePath
			switch scenario {
			case "untracked":
				remotePath, localPath = "notes.txt", "notes.txt"
			case "ignored":
				remotePath, localPath = "config/demo/private.txt", "config/demo/private.txt"
			case "file blocks directory":
				remotePath, localPath = "data/new/child.conf", "data/new"
			case "directory blocks file":
				remotePath, localPath = "data/new", "data/new/runtime.db"
			case "ignored parent":
				remotePath, localPath = "config/demo/private.txt/child.conf", "config/demo/private.txt"
			case "ignored directory":
				remotePath, localPath = "config/demo/private.txt", "config/demo/private.txt/runtime.db"
			}
			writeIncomingFile(t, laptop, remotePath, "remote content\n")
			if strings.HasPrefix(scenario, "ignored") {
				runGit(t, laptop, "add", "-f", remotePath)
			}
			pushIncoming(t, laptop)
			// Check once while clean, then introduce the collision to exercise the
			// second check at approval as well as a refreshed button state.
			approved, err := s.Incoming(context.Background())
			if err != nil || !approved.CanPull {
				t.Fatalf("clean review=%+v err=%v", approved, err)
			}
			if scenario == "deleted" {
				if err := os.Remove(filepath.Join(cfg.RootDir, localPath)); err != nil {
					t.Fatal(err)
				}
			} else {
				writeIncomingFile(t, cfg.RootDir, localPath, "local content\n")
			}
			if scenario == "staged" {
				runGit(t, cfg.RootDir, "add", localPath)
			}
			review, err := s.Incoming(context.Background())
			if err != nil || review.CanPull || review.BlockedReason != "checkout_conflict" {
				t.Fatalf("collision accepted: review=%+v err=%v", review, err)
			}
			if _, err := s.Pull(context.Background(), PullRequest{ExpectedState: approved.ExpectedState}); !errors.Is(err, ErrPullBlocked) {
				t.Fatalf("late collision not blocked: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(cfg.RootDir, localPath))
			if scenario == "deleted" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected download restored a local deletion")
			} else if scenario != "deleted" && (err != nil || string(data) != "local content\n") {
				t.Fatalf("rejected download changed local content: %v", err)
			}
			if got := strings.TrimSpace(gitOutput(t, cfg.RootDir, "rev-parse", "HEAD")); got != approved.HeadCommit {
				t.Fatal("rejected download moved HEAD")
			}
		})
	}
}
