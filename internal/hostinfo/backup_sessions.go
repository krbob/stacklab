package hostinfo

import (
	"path/filepath"
	"strings"
)

type sudoProcess struct{ boot, pid, uid string }

// Keep correlation local to a single journal read. A split or ambiguous
// sequence stays visible. Never drop records or change their cursors.
type backupSessions map[sudoProcess]int

func (s backupSessions) observe(raw map[string]any, entries []StacklabLogEntry, helper string) {
	if helper == "" || raw["_COMM"] != "sudo" || raw["SYSLOG_IDENTIFIER"] != "sudo" {
		return
	}
	boot, _ := raw["_BOOT_ID"].(string)
	pid, _ := raw["_PID"].(string)
	uid, _ := raw["_UID"].(string)
	if boot == "" || pid == "" || uid == "" {
		return
	}
	key := sudoProcess{boot, pid, uid}
	open, pending := s[key]
	delete(s, key)
	i := len(entries) - 1
	entry := entries[i]
	if entry.Level != "info" {
		return
	}
	if raw["PRIORITY"] == "5" && routineBackupCommand(entry.Message, helper) {
		s[key] = -1
		return
	}
	if !pending || raw["PRIORITY"] != "6" {
		return
	}
	const prefix = "pam_unix(sudo:session): session "
	switch entry.Message {
	case prefix + "opened for user root(uid=0) by (uid=" + uid + ")",
		prefix + "opened for user root(uid=0) by stacklab(uid=" + uid + ")":
		if open < 0 {
			s[key] = i
		}
	case prefix + "closed for user root":
		if open >= 0 {
			entries[open].BackupSession = true
			entries[i].BackupSession = true
		}
	}
}

func routineBackupCommand(message, helper string) bool {
	user, fields, ok := strings.Cut(message, " : ")
	if !ok || strings.TrimSpace(user) != "stacklab" || !filepath.IsAbs(helper) {
		return false
	}
	_, command, ok := strings.Cut(fields, " ; USER=root ; COMMAND=")
	if !ok || !strings.HasPrefix(command, helper+" ") {
		return false
	}
	args := strings.TrimPrefix(command, helper+" ")
	switch args {
	case "service-config", "prepare-restore --probe", "check-restore --probe",
		"check-restores --probe", "apply-restore --probe", "release-restore --probe", "check-target --probe":
		return true
	}
	action, target, _ := strings.Cut(args, " ")
	flag, name, _ := strings.Cut(target, " ")
	return (action == "archive" || action == "check-target") &&
		(flag == "--path" || flag == "--volume") && name != ""
}
