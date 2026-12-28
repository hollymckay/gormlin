import { useConnectionLost } from '../shell/RemoteConnectionStatus';
import { stateFor } from '../state-vocab';
import { OnboardingStateRow } from './OnboardingStateRow';

/** Shown in place of the route's own row from Continue with ChatGPT until the sign-in has ended. */
export function SignInWaitRow() {
  const lost = useConnectionLost();
  return <>
    <OnboardingStateRow state={stateFor('running')} plain line={lost ? 'Gormlin goes on with the sign-in when the connection is back.'
      : 'Gormlin is waiting for you to sign in to ChatGPT in your browser.'} />
    <p>There is no time limit: take as long as you need. This page goes on by itself once you have signed in.</p>
  </>;
}
