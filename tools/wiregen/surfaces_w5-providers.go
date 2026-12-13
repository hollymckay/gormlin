package main

func init() {
	surfaces = append(surfaces,
		Surface{
			Name: "providers",
			Pkg:  "github.com/jeffpierce/gormlin/internal/bridge",
			Roots: []string{
				"ProviderTopology", "ProviderProbeOutcomeRequest", "ProviderProbeOutcomeReply",
				"ProviderAccountUpdate", "ProviderAccountUpdateReply", "ProviderAccountSignIn", "ProviderAccountSignInReply",
				"ProviderRouteEnrollment", "ProviderRouteEnrollmentReply", "ProviderEnrollment", "ProviderEnrollmentReply",
				"ConnectionCancelRequest", "ConnectionCancelReply",
				"ProviderModelsRequest", "ProviderModelsReply",
				"SourceModelsRequest", "SourceModelsReply", "SourceModelsReadRequest", "SourceModelsReadReply",
				"CredentialDiscoveryRequest", "CredentialDiscoverySnapshot",
				"CodexInstallRequest", "CodexInstallObservation",
				"ClaudeCodeInstallCommand", "ClaudeCodeInstallReply", "ClaudeCodeSignInCommand", "ClaudeCodeSignInReply",
				"APIKeyConnectCommand", "APIKeyConnectReply", "CompatPresetsRequest", "CompatPresetsReply",
				"PalaceEmbeddersRequest", "PalaceEmbeddersReply",
			},
			Schemas: []string{
				"ProviderProbeOutcomeSchema", "ProviderTopologySchema", "ProviderAccountUpdateSchema", "ProviderAccountSignInSchema", "ProviderRouteEnrollmentSchema",
				"ProviderModelsReadSchema", "ProviderModelsRefreshSchema", "SourceModelsSchema", "SourceModelsReadSchema", "CredentialDiscoverySchema",
				"CodexInstallSchema", "ClaudeCodeInstallSchema", "ClaudeCodeSignInSchema", "ClaudeCodeInstallCommandLine", "OnboardingAPIKeySchema", "CompatPresetsSchema",
				"PalaceEmbeddersSchema",
			},
			Open: []string{"OpaqueID", "CredentialReferenceID"},
		},
		Surface{
			Name:    "onboardingLocal",
			Pkg:     seamPkg,
			Roots:   []string{"LocalModelQuery", "LocalModelCommand", "LocalModelSnapshot", "LocalModelSetupJob", "LocalModelSetupJobsPage"},
			Schemas: []string{"OnboardingLocalModelsSchema"},
			Open:    []string{"OpaqueID"},
		},
		Surface{
			Name:    "onboardingWorkspace",
			Pkg:     seamPkg,
			Roots:   []string{"RepositoryRequest", "WorkspaceSnapshot"},
			Schemas: []string{"OnboardingWorkspaceSchema"},
			Open:    []string{"OpaqueID"},
		},
		Surface{
			Name:  "expectedBinding",
			Pkg:   seamPkg,
			Roots: []string{"BindingIntent"},
			Open:  []string{"OpaqueID"},
		},
	)
}
