package seam

// Schema names of the Palace bridge routes. The bridge registers them; the
// generated TypeScript wire layer exports the same strings.
const (
	SchemaPalaceDatabases           = "gormlin.palace.databases.v1"
	SchemaPalaceRecent              = "gormlin.palace.recent.v1"
	SchemaPalaceSet                 = "gormlin.palace.set.v1"
	SchemaPalaceDatabaseCreate      = "gormlin.palace.database.create.v1"
	SchemaPalaceGraphQuery          = "gormlin.palace.graph.query.v1"
	SchemaPalaceGraphMutate         = "gormlin.palace.graph.mutate.v1"
	SchemaPalaceIndexStart          = "gormlin.palace.index.start.v1"
	SchemaPalaceIndexStatus         = "gormlin.palace.index.status.v1"
	SchemaPalaceIndexControl        = "gormlin.palace.index.control.v1"
	SchemaPalaceIndexEstimate       = "gormlin.palace.index.estimate.v1"
	SchemaPalaceMemoryQuery         = "gormlin.palace.memory.query.v1"
	SchemaPalaceMemoryGet           = "gormlin.palace.memory.get.v1"
	SchemaPalaceMemoryMutate        = "gormlin.palace.memory.mutate.v1"
	SchemaPalaceRecallQuery         = "gormlin.palace.recall.query.v1"
	SchemaPalaceCitationsQuery      = "gormlin.palace.citations.query.v1"
	SchemaPalaceSimilarityNeighbors = "gormlin.palace.similarity.neighbors.v1"
	SchemaPalaceSimilarityStats     = "gormlin.palace.similarity.stats.v1"
	SchemaPalaceSimilarityTask      = "gormlin.palace.similarity.task.v1"
	SchemaPalaceSemanticEmbed       = "gormlin.palace.semantic.embed.v1"
	SchemaPalaceSemanticSearch      = "gormlin.palace.semantic.search.v1"
)
