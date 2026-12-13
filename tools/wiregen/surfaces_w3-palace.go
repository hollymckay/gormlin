package main

func init() {
	surfaces = append(surfaces, Surface{
		Name: "palace",
		Pkg:  seamPkg,
		Roots: []string{
			"PalaceDatabase", "PalaceDatabaseCreate", "PalaceDatabaseCreateReceipt",
			"PalaceMemory", "PalaceMemoryQuery", "PalaceMemoryPage", "PalaceMemoryMutation", "PalaceMemoryReceipt",
			"PalaceGraphQuery", "PalaceGraphPage", "PalaceGraphMutation", "PalaceGraphReceipt",
			"PalaceIndexStart", "PalaceIndexQuery", "PalaceIndexControl", "PalaceIndexRun", "PalaceIndexStatus", "PalaceIndexEstimateQuery", "PalaceIndexEstimate",
			"PalaceEmbedRequest", "PalaceEmbedReceipt", "PalaceSemanticQuery", "PalaceSemanticPage",
			"PalaceRecallRequest", "PalaceRecallPage",
			"PalaceCitationsQuery", "PalaceCitationsReply",
			"PalaceBootstrapRequest", "PalaceBootstrapResponse",
			"PalaceSimilarityNeighborsRequest", "PalaceSimilarityNeighborsReply", "PalaceSimilarityStatsRequest", "PalaceSimilarityStatsReply",
			"PalaceSimilarityTaskRequest", "PalaceSimilarityTaskReply",
			"PalaceDatabasesReply", "PalaceRecentRequest", "PalaceRecentReply", "PalaceSetRequest", "PalaceMemoryGetRequest",
		},
		Schemas: []string{"SchemaPalaceDatabases", "SchemaPalaceRecent", "SchemaPalaceSet", "SchemaPalaceDatabaseCreate", "SchemaPalaceGraphQuery", "SchemaPalaceGraphMutate", "SchemaPalaceIndexStart", "SchemaPalaceIndexStatus", "SchemaPalaceIndexControl", "SchemaPalaceIndexEstimate", "SchemaPalaceMemoryQuery", "SchemaPalaceMemoryGet", "SchemaPalaceMemoryMutate", "SchemaPalaceRecallQuery", "SchemaPalaceCitationsQuery", "SchemaPalaceBootstrap", "SchemaPalaceSimilarityNeighbors", "SchemaPalaceSimilarityStats", "SchemaPalaceSimilarityTask", "SchemaPalaceSemanticEmbed", "SchemaPalaceSemanticSearch"},
		Open:    []string{"OpaqueID"},
	})
}
