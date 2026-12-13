package conversation

import ()

func hexOf(id string) string {
	name := transcriptFileName(id)
	return name[len("gen-") : len(name)-len(".jsonl")]
}
