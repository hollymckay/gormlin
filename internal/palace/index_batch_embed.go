package palace

// index_batch_embed.go - how an index batch's piece inputs become vectors,
// split out of index_batch_commit.go at a function boundary for the 300-line
// file limit.

import (
	"context"
	"errors"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// embedIndexGroup embeds one batch: inputs[i] are ready item i's pieces.
// vectors[i] holds one vector per piece where results[i] is nil; one refused
// piece fails its whole record (a record is indexed only with every piece,
// memoryVectorsComplete). err is set only for cancellation.
func (s *IndexService) embedIndexGroup(ctx context.Context, inputs [][]string) (vectors [][][]float32, results []error, profile seam.PalaceEmbeddingProfile, profiled bool, err error) {
	var flat []string
	for _, pieces := range inputs {
		flat = append(flat, pieces...)
	}
	got, refused, profile, profiled, err := s.embedIndexInputs(ctx, flat)
	if err != nil {
		return nil, nil, profile, false, err
	}
	vectors, results = make([][][]float32, len(inputs)), make([]error, len(inputs))
	at := 0
	for i, pieces := range inputs {
		for k := range pieces {
			if refused[at+k] != nil {
				results[i] = refused[at+k]
				break
			}
		}
		if results[i] == nil {
			vectors[i] = got[at : at+len(pieces)]
		}
		at += len(pieces)
	}
	return vectors, results, profile, profiled, nil
}

// embedIndexInputs embeds inputs, one result per input. A hosted embedder gets
// one request per indexBatchInputs inputs, all sent at once (the embedder's
// gate bounds the requests in flight). If a request is refused for a reason of
// its own (not a rate limit or an outage), each of its inputs is sent alone,
// so one refused input fails alone. A rate limit or outage that outlasts the
// retries (embedRemoteRetrying) fails every input of the request with its
// cause: sending them one by one would only repeat the refusal 32 times. Local
// Ollama gets one input per request. err is set only for cancellation;
// vectors[i] is set where results[i] is nil.
func (s *IndexService) embedIndexInputs(ctx context.Context, inputs []string) (vectors [][]float32, results []error, profile seam.PalaceEmbeddingProfile, profiled bool, err error) {
	vectors, results = make([][]float32, len(inputs)), make([]error, len(inputs))
	if !s.store.embeddingIsRemote(ctx) {
		for i := range inputs {
			got, p, oneErr := s.store.generateEmbeddings(ctx, inputs[i:i+1])
			if errors.Is(oneErr, context.Canceled) || errors.Is(oneErr, context.DeadlineExceeded) || ctx.Err() != nil {
				if ctx.Err() != nil {
					oneErr = ctx.Err()
				}
				return nil, nil, profile, false, oneErr
			}
			if oneErr != nil {
				results[i] = oneErr
				continue
			}
			vectors[i], profile, profiled = got[0], p, true
		}
		return vectors, results, profile, profiled, nil
	}
	type chunkOut struct {
		profile  seam.PalaceEmbeddingProfile
		profiled bool
		err      error
	}
	var chunks [][2]int
	for lo := 0; lo < len(inputs); lo += indexBatchInputs {
		chunks = append(chunks, [2]int{lo, min(lo+indexBatchInputs, len(inputs))})
	}
	outs := make([]chunkOut, len(chunks))
	var wg sync.WaitGroup
	for c, span := range chunks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := &outs[c]
			o.profile, o.profiled, o.err = s.embedRemoteChunk(ctx, inputs[span[0]:span[1]], vectors[span[0]:span[1]], results[span[0]:span[1]])
		}()
	}
	wg.Wait()
	for _, o := range outs {
		if o.err != nil {
			return nil, nil, profile, false, o.err
		}
		if o.profiled && !profiled {
			profile, profiled = o.profile, true
		}
	}
	return vectors, results, profile, profiled, nil
}

// embedRemoteChunk embeds one request's inputs into vectors and results (the
// chunk's own slices of embedIndexInputs's). err is set only for cancellation.
func (s *IndexService) embedRemoteChunk(ctx context.Context, inputs []string, vectors [][]float32, results []error) (profile seam.PalaceEmbeddingProfile, profiled bool, err error) {
	if len(inputs) > 1 {
		got, p, batchErr := s.embedRemoteRetrying(ctx, inputs)
		if ctx.Err() != nil {
			return profile, false, ctx.Err()
		}
		if batchErr == nil {
			copy(vectors, got)
			return p, true, nil
		}
		if remoteOutage(batchErr) {
			for i := range results {
				results[i] = batchErr
			}
			return profile, false, nil
		}
	}
	for i := range inputs {
		got, p, oneErr := s.embedRemoteRetrying(ctx, inputs[i:i+1])
		if errors.Is(oneErr, context.Canceled) || errors.Is(oneErr, context.DeadlineExceeded) || ctx.Err() != nil {
			if ctx.Err() != nil {
				oneErr = ctx.Err()
			}
			return profile, false, oneErr
		}
		if oneErr != nil {
			results[i] = oneErr
			continue
		}
		vectors[i], profile, profiled = got[0], p, true
	}
	return profile, profiled, nil
}
