package usage

import (
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type groupProjection struct {
	index         map[string]int
	bucketIndexes []map[string]int
}

func newGroupProjection() *groupProjection { return &groupProjection{index: map[string]int{}} }

// bucketKey renders a bucket's identity as its map key. The attempt's totals
// are added after this key is taken, so equal identities share a key and the
// rendered bytes stay identical to the previous per-append marshal.
func bucketKey(b seam.UsageBucket) (string, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return string(raw), nil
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
// attempt to it; it neither builds nor encodes a bucket, so one attempt's
// bucket is constructed and marshaled once rather than once per group.
func addBucket(buckets *[]seam.UsageBucket, indexes map[string]int, v seam.UsageAttemptView, b seam.UsageBucket, key string) error {
	index, ok := indexes[key]
	if !ok {
		index = len(*buckets)
		indexes[key] = index
		*buckets = append(*buckets, b)
	}
	return accumulate(&(*buckets)[index].Totals, v)
}
