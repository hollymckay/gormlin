import { StatusIndicator } from '../primitives/status-indicator';
import { stateFor, type PresentationState } from '../state-vocab';
import './LiveCluster.css';

export interface LiveClusterCounts {
  readonly running?: number;
  readonly holds?: number; // not shown: the waiting chip reads the host alerts badge
}

/** Unseen problems from Admin > Diagnostics, each one something the person
 * can act on; null when the count is not known. */
export interface HostProblemCounts { readonly errors: number }

export interface LiveClusterProps {
  /** The last work snapshot the host gave; a failed read keeps the previous one. */
  readonly counts?: LiveClusterCounts;
  /** The host alerts badge's waiting_count, the one fact the Board card and tab badge show; undefined while not known. */
  readonly waiting?: number;
  /** True when dispatch has stopped at a ceiling; the waiting chip then reads as a stop and no count conveys it. */
  readonly ceilingStopped?: boolean;
  readonly problems?: HostProblemCounts | null;
  readonly onOpenDiagnostics?: () => void;
  /** Running and hold counts open the Board, where the work and the holds inbox live. */
  readonly onOpenBoard?: () => void;
}
interface ChipProps {
  readonly count: number | string; readonly state: PresentationState; readonly className: string; readonly word: string;
  /** What the number counts, in words, for the accessible name and the tooltip. */
  readonly counts: string; readonly opens: string; readonly onOpen?: () => void;
}

/** A chip is drawn only with a count; an unknown count draws nothing. */
function ClusterChip({ count, state, className, word, counts, opens, onOpen }: ChipProps) {
  const label = typeof count === 'string' ? counts : `${count} ${counts}`;
  const body = <>
    <StatusIndicator state={state} inheritColor showWord={false} />
    <span className="gormlinLiveCluster__count">{count}</span>
    <span className="gormlinLiveCluster__word">{word}</span>
  </>;
  if (!onOpen) return <div className={`gormlinLiveCluster__chip ${className}`} role="group" aria-label={label} title={label}>{body}</div>;
  return <button type="button" className={`gormlinLiveCluster__chip gormlinLiveCluster__chip--action ${className}`} aria-label={`${label}. ${opens}`} title={`${label}. ${opens}`} onClick={onOpen}>{body}</button>;
}

const plural = (count: number, one: string, many: string) => (count === 1 ? one : many);

export function LiveCluster({ counts, waiting, ceilingStopped, problems, onOpenDiagnostics, onOpenBoard }: LiveClusterProps) {
  const running = counts?.running;
  const errors = problems?.errors;
  return (
    <div className="gormlinLiveCluster" role="group" aria-label="Work">
      {running !== undefined && <ClusterChip count={running} state={stateFor('running')} word="running" counts="work items running now"
        opens="Opens the Board." className="gormlinLiveCluster__chip--running" onOpen={onOpenBoard} />}
      {ceilingStopped === true
        ? <ClusterChip count="!" state={stateFor('failed')} word="stopped" counts="dispatch stopped at a ceiling"
          opens="Opens the Board." className="gormlinLiveCluster__chip--failed" onOpen={onOpenBoard} />
        : waiting !== undefined && <ClusterChip count={waiting} state={stateFor('holding')} word="waiting on you" counts="items waiting on your ruling"
          opens="Opens the Board." className="gormlinLiveCluster__chip--holding" onOpen={onOpenBoard} />}
      {errors !== undefined && <ClusterChip count={errors} state={stateFor(errors > 0 ? 'failed' : 'healthy')}
        word={plural(errors, 'needs you', 'need you')} counts={plural(errors, 'problem needs you', 'problems need you')} opens="Open Diagnostics."
        className={errors > 0 ? 'gormlinLiveCluster__chip--failed' : 'gormlinLiveCluster__chip--neutral'} onOpen={onOpenDiagnostics} />}
    </div>
  );
}

export default LiveCluster;
