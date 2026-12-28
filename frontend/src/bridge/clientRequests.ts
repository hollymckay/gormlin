import { requestsAcrossDrops } from './acrossDrops';
import { askUserRequests } from './askUserClient';
import { securityRequests } from './securityClient';
import { webmcpRequests } from './webmcpClient';
import { planRequests } from './planClient';
import { alertsRequests } from './alertsClient';
import { goalsRequests } from './goalsClient';
import { discordRequests } from './discordClient';
import { goalEfficiencyRequests } from './goalEfficiencyClient';
import { childResultRequests } from './childResultClient';
import { contextStatusRequests } from './contextStatusClient';
import { claudeCodeSetupRequests, type SchemaEvent } from './claudeCodeSetupClient';
import { codexInstallRequests } from './codexInstallClient';
import { conversationRequests } from './conversationClient';
import { computerUseRequests } from './computerUseClient';
import { conversationModelChoiceRequests } from './conversationModelChoiceClient';
import { routePoolsRequests } from './routePoolsClient';
import { secureBrowsingRequests } from './secureBrowsingClient';
import { conversationWorkspaceRequests } from './conversationWorkspaceClient';
import { credentialDiscoveryRequests } from './credentialDiscoveryClient';
import { compatPresetsRequests } from './compatPresetsClient';
import { palaceEmbeddersRequests } from './palaceEmbeddersClient';
import { dagRequests } from './dagClient';
import { globalWorkRequests } from './globalWorkClient';
import { heartbeatRequests } from './heartbeatClient';
import { hostDiagnosticsRequests } from './hostDiagnosticsClient';
import { imageImportRequests } from './imageImportClient';
import { jobsRequests } from './jobsClient';
import { jobFilesRequests } from './jobFilesClient';
import { storageRequests } from './storageClient';
import { liveControlRequests } from './liveControlClient';
import { mcpClientRequests } from './mcpClient';
import { ms365Requests } from './ms365Client';
import { nativeCatalogRequests } from './nativeCatalogClient';
import { nativeFilePickRequests } from './nativeFilePickClient';
import { nativeZoomRequests } from './nativeZoomClient';
import { onboardingAPIKeyRequests } from './onboardingAPIKeyClient';
import { onboardingLocalRequests } from './onboardingLocalClient';
import { onboardingWorkspaceRequests } from './onboardingWorkspaceClient';
import { orphanRecoveryRequests } from './orphanRecoveryClient';
import { palaceRequests } from './palaceClient';
import { providerAdminRequests } from './providerAdminClient';
import { providerModelsRequests } from './providerModelsClient';
import { providerRouteEnrollmentRequests } from './providerRouteEnrollmentClient';
import { providerAccountRequests } from './providerAccountClient';
import { turnRouteRequests } from './turnRouteClient';
import { pricingRequests } from '../pricing/pricingClient';
import { recoveryRequests } from './recoveryRequests';
import { configRequests } from './configClient';
import { policyParkRequests } from './policyParkClient';
import { reviewRequests } from './reviewClient';
import { runArtifactsRequests } from './runArtifactsClient';
import { fileOpenRequests } from './fileOpenClient';
import { artifactRequests } from './artifactClient';
import { runReviewRequests } from './runReviewClient';
import { sourceModelsRequests } from './sourceModelsClient';
import { teamsRequests } from './teamsClient';
import { usageRequests } from '../usage/usageClient';
import { usageHistoryRequests } from '../usage/usageHistoryClient';
import { subscriptionComparisonRequests } from '../usage/subscriptionClient';
import { billingReportRequests } from '../usage/billingReportClient';
import { workerRosterRequests } from './workerRosterClient';
import { uiEventRequests } from './uiEventClient';
import { clipboardRequests } from './clipboardClient';
export type RecoveryClient = ReturnType<typeof recoveryRequests>;
type EventListener = (event: SchemaEvent) => void;

/** deadlineMs: omitted uses the client's timeoutMs (none by default); null arms no timer at all. */
export type ClientRequest = (kind: string, schema: string, payload: Record<string, unknown>, replies: readonly string[], deadlineMs?: number | null, observeCorrelation?: (correlationID: string) => void) => Promise<unknown>;

export function composeClientRequests(request: ClientRequest, subscribeEvents: (fn: EventListener) => () => void, recovery: RecoveryClient) {
  const lasting = requestsAcrossDrops(request);
  return {
    ...askUserRequests(request),
    ...securityRequests(request),
    ...webmcpRequests(request),
    ...planRequests(request),
    ...hostDiagnosticsRequests(request),
    ...uiEventRequests(request),
    ...clipboardRequests(request),
    ...onboardingAPIKeyRequests(request),
    ...conversationWorkspaceRequests(request),
    ...onboardingWorkspaceRequests(request),
    ...onboardingLocalRequests(request),
    ...claudeCodeSetupRequests(request, subscribeEvents),
    ...codexInstallRequests(request),
    ...reviewRequests(request),
    ...runArtifactsRequests(request),
    ...fileOpenRequests(request),
    ...artifactRequests(request),
    ...runReviewRequests(request),
    ...alertsRequests(request),
    ...goalsRequests(request),
    ...discordRequests(lasting),
    ...goalEfficiencyRequests(request),
    ...palaceRequests(request, lasting),
    ...recovery,
    ...usageRequests(request),
    ...usageHistoryRequests(request),
    ...billingReportRequests(request),
    ...subscriptionComparisonRequests(request),
    ...pricingRequests(request),
    ...conversationRequests(request),
    ...computerUseRequests(request),
    ...conversationModelChoiceRequests(request),
    ...routePoolsRequests(lasting),
    ...secureBrowsingRequests(lasting),
    ...configRequests(lasting),
    ...policyParkRequests(request),
    ...orphanRecoveryRequests(request),
    ...imageImportRequests(request),
    ...jobsRequests(request),
    ...jobFilesRequests(request),
    ...storageRequests(lasting),
    ...teamsRequests(request),
    ...heartbeatRequests(lasting),
    ...providerAdminRequests(request),
    ...childResultRequests(request),
    ...contextStatusRequests(request),
    ...nativeCatalogRequests(request),
    ...dagRequests(request),
    ...liveControlRequests(request),
    ...mcpClientRequests(request),
    ...ms365Requests(request),
    ...providerModelsRequests(request),
    ...providerRouteEnrollmentRequests(request),
    ...providerAccountRequests(request, lasting),
    ...turnRouteRequests(request),
    ...credentialDiscoveryRequests(request),
    ...compatPresetsRequests(request),
    ...palaceEmbeddersRequests(request),
    ...sourceModelsRequests(request),
    ...nativeFilePickRequests(request),
    ...nativeZoomRequests(request),
    ...globalWorkRequests(request),
    ...workerRosterRequests(request),
  };
}

export { recoveryRequests };
