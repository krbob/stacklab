package hostinfo

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBackupPAMSessionPairing(t *testing.T) {
	const helper = "/usr/lib/stacklab/bin/stacklab-backup-helper"
	const command = "stacklab : PWD=/srv/stacklab ; USER=root ; COMMAND=" + helper + " archive --path /data"
	const open = "pam_unix(sudo:session): session opened for user root(uid=0) by (uid=104)"
	const closeSession = "pam_unix(sudo:session): session closed for user root"
	line := func(pid, priority, message string) string {
		b, err := json.Marshal(map[string]string{
			"_COMM": "sudo", "SYSLOG_IDENTIFIER": "sudo", "_BOOT_ID": "boot-a",
			"_PID": pid, "_UID": "104", "MESSAGE": message, "PRIORITY": priority,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cmd := line("42", "5", command)
	begin := line("42", "6", open)
	end := line("42", "6", closeSession)
	probe := line("77", "5", strings.Replace(command, "archive --path /data", "apply-restore --probe", 1))
	for _, tt := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"interleaved processes", []string{cmd, begin, probe, line("77", "6", open), end, line("77", "6", closeSession)}, "010111"},
		{"volume archive", []string{strings.Replace(cmd, "--path /data", "--volume data", 1), begin, end}, "011"},
		{"volume check", []string{strings.Replace(cmd, "archive --path /data", "check-target --volume data", 1), begin, end}, "011"},
		{"missing command", []string{begin, end}, "00"},
		{"partial batch", []string{cmd, begin}, "00"},
		{"different PID", []string{cmd, begin, line("43", "6", closeSession)}, "000"},
		{"different boot", []string{cmd, begin, strings.Replace(end, "boot-a", "boot-b", 1)}, "000"},
		{"wrong UID", []string{cmd, line("42", "6", strings.Replace(open, "104", "105", 1)), end}, "000"},
		{"wrong sender", []string{strings.ReplaceAll(cmd, "sudo", "other"), begin, end}, "000"},
		{"another command", []string{strings.Replace(cmd, helper, helper+"-other", 1), begin, end}, "000"},
		{"restore action", []string{strings.Replace(cmd, "archive", "apply-restore", 1), begin, end}, "000"},
		{"warning", []string{cmd, begin, line("42", "4", closeSession)}, "000"},
		{"failure between messages", []string{cmd, begin, line("42", "3", "permission denied"), end}, "0000"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := parseJournalEntries([]byte(strings.Join(tt.lines, "\n")), helper)
			if err != nil || len(entries) != len(tt.lines) {
				t.Fatalf("entries=%d, err=%v", len(entries), err)
			}
			for i, e := range entries {
				if e.BackupSession != (tt.want[i] == '1') {
					t.Errorf("entry %d %q: backup_session=%t", i, e.Message, e.BackupSession)
				}
			}
		})
	}
}
