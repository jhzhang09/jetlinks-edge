package handler

import (
	"testing"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestAssignTagIDDoesNotMoveForeignTag(t *testing.T) {
	local := &core.Tag{ID: "local", Name: "temp", GroupID: "g1"}
	inGroup := map[string]*core.Tag{"local": local}
	byName := map[string]*core.Tag{"temp": local}

	sameName := core.Tag{ID: "other-group", Name: "temp"}
	assignTagID(&sameName, inGroup, byName)
	if sameName.ID != "local" {
		t.Fatalf("foreign id overwrote the local tag, id=%s", sameName.ID)
	}

	fresh := core.Tag{ID: "other-group", Name: "pressure"}
	assignTagID(&fresh, inGroup, byName)
	if fresh.ID == "" || fresh.ID == "other-group" {
		t.Fatalf("foreign id was kept for a new name, id=%s", fresh.ID)
	}
}
