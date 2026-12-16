package cmd

import (
	"encoding/json"
	"os"
	"testing"
	"time"
	"whoisthat-core/structs"
)

func testGroupWarning(t *testing.T, msgChan chan []byte) structs.Warning {
	t.Helper()
	raw := waitForMessage(t, msgChan, "warn", 2*time.Second)
	var envelope struct {
		Data structs.Warning `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal warning: %v", err)
	}
	return envelope.Data
}

func TestTestGroupDoesNotReadOtherGroups(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)
	target, err := cmd.DB.AddGroup("Target", "")
	if err != nil {
		t.Fatalf("AddGroup target: %v", err)
	}
	other, err := cmd.DB.AddGroup("Other", "")
	if err != nil {
		t.Fatalf("AddGroup other: %v", err)
	}
	// An undecryptable ciphertext would mark the database read-only if an
	// unrelated group were read. The scoped test-group must never touch it.
	if err := os.WriteFile(cmd.DB.GetGroupConfigFilePath(other.Id), []byte(`{"ciphertext":"AAAA"}`), 0600); err != nil {
		t.Fatalf("corrupt unrelated group: %v", err)
	}

	cmd.TestGroup(structs.TestGroupData{GroupId: target.Id}, pm)

	warning := testGroupWarning(t, msgChan)
	if warning.Key != "test-group-failed" || warning.Content != "no profiles in group" {
		t.Fatalf("warning = %+v, want test-group-failed / no profiles in group", warning)
	}
	if got := cmd.DB.Status().State; got != "ok" {
		t.Fatalf("database state = %q, want ok (unrelated group was read)", got)
	}
	select {
	case raw := <-msgChan:
		t.Fatalf("unexpected message for empty group: %s", raw)
	default:
	}
}

func TestTestGroupMissingAndEmptyGroupsKeepErrorText(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)
	empty, err := cmd.DB.AddGroup("Empty", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}

	for _, groupID := range []int{999999, empty.Id} {
		cmd.TestGroup(structs.TestGroupData{GroupId: groupID}, pm)
		warning := testGroupWarning(t, msgChan)
		if warning.Key != "test-group-failed" || warning.Content != "no profiles in group" {
			t.Errorf("group %d: warning = %+v, want test-group-failed / no profiles in group", groupID, warning)
		}
		select {
		case raw := <-msgChan:
			t.Fatalf("group %d: unexpected message: %s", groupID, raw)
		default:
		}
	}
}
