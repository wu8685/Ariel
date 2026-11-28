package toolcontract

import "testing"

func Test0152PostGroupVersionGate(t *testing.T) {
	if Version != 15 {
		t.Fatalf("toolset=%d want=15", Version)
	}
	for version := 1; version <= 14; version++ {
		_, declared := DefinitionFor(version, "post_group")
		found := false
		for _, tool := range DynamicTools(version) {
			if tool["name"] == "post_group" {
				found = true
			}
		}
		if declared != (version >= 14) || found != declared {
			t.Fatalf("version=%d declared=%t found=%t", version, declared, found)
		}
	}
}
