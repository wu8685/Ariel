package toolcontract

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
)

func Test0152P2ToolsetDefinitionSnapshots(t *testing.T) {
	body, err := os.ReadFile("testdata/toolset-snapshots.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(body, &expected); err != nil {
		t.Fatal(err)
	}
	for version := 1; version <= Version; version++ {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			encoded, err := json.Marshal(DynamicTools(version))
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
			if digest != expected[strconv.Itoa(version)] {
				t.Fatalf("toolset %d definitions changed: sha256=%s", version, digest)
			}
		})
	}
}
