package usage

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type groupProjection struct {
	index         map[string]int
	bucketIndexes []map[string]int
}

func newGroupProjection() *groupProjection { return &groupProjection{index: map[string]int{}} }

// bucketKeys memoizes a bucket's identity for one summary: one serialization
// per distinct raw bucket, reused by the totals bucket and all four group
// paths. The map key is the bucket with its totals zeroed, which keeps it a
// comparable struct and keeps the encoded string byte-identical to the
// previous per-append marshal. Two distinct malformed strings can marshal to
// the same bytes; that collision is preserved, because the encoded JSON string
// is still the grouping key.
type bucketKeys map[seam.UsageBucket]string

func (keys bucketKeys) key(b seam.UsageBucket) string {
	raw := b
	raw.Totals = seam.UsageTotals{}
	if key, ok := keys[raw]; ok {
		return key
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		// Unreachable by type: every field here is a number, a plain string or
		// a *string, so encoding/json cannot fail on this value.
		panic(fmt.Sprintf("usage: bucket identity marshal failed: %v", err))
	}
	key := string(encoded)
	keys[raw] = key
	return key
}

func (g *groupProjection) add(groups *[]seam.UsageGroup, id string, v seam.UsageAttemptView, b seam.UsageBucket, key string) error {
	index, ok := g.index[id]
	if !ok {
		index = len(*groups)
		g.index[id] = index
		*groups = append(*groups, seam.UsageGroup{ID: id, Buckets: []seam.UsageBucket{}})
		g.bucketIndexes = append(g.bucketIndexes, map[string]int{})
	}
	group := &(*groups)[index]
	if err := accumulate(&group.Totals, v); err != nil {
		return err
	}
	if group.StartedAt == nil || v.Attribution.AdmittedAt.Before(*group.StartedAt) {
		started := v.Attribution.AdmittedAt
		group.StartedAt = &started
	}
	if v.FinishedAt != nil && (group.EndedAt == nil || v.FinishedAt.After(*group.EndedAt)) {
		ended := *v.FinishedAt
		group.EndedAt = &ended
	}
	return addBucket(&group.Buckets, g.bucketIndexes[index], v, b, key)
}

// addBucket files the caller's bucket under the caller's key and adds this
// attempt to it; it neither builds nor encodes a bucket. The caller's memoized
// bucketKeys holds the one serialization per distinct bucket, and that key is
// shared by the totals bucket and every group path in the same read.
func addBucket(buckets *[]seam.UsageBucket, indexes map[string]int, v seam.UsageAttemptView, b seam.UsageBucket, key string) error {
	index, ok := indexes[key]
	if !ok {
		index = len(*buckets)
		indexes[key] = index
		*buckets = append(*buckets, b)
	}
	return accumulate(&(*buckets)[index].Totals, v)
}
