package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
)

// snapshotID binds one normalized resource, never a collection shared across
// tenants. A change to an unrelated service must not invalidate a good task.
func snapshotID(v any) string {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return "invalid"
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}
