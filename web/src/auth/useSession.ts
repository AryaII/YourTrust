import { createContext, useContext, useSyncExternalStore } from 'react';
import { session } from '../api/client';
import type { SessionState } from './session';
import type { LoginTrigger } from '../lib/telemetry';

export function useSession(): SessionState {
  return useSyncExternalStore(session.subscribe, session.getState);
}

/** Opens the login prompt 「完整功能请登录」 (FR-AC-8) and records `login_prompted`. */
export const LoginPromptContext = createContext<(trigger: LoginTrigger) => void>(() => {});

export function useLoginPrompt(): (trigger: LoginTrigger) => void {
  return useContext(LoginPromptContext);
}

/**
 * For a write button: `guard('vote', () => doVote())` runs the action for a user and opens the login prompt
 * for a guest (no request is sent).
 */
export function useRequireLogin() {
  const { status } = useSession();
  const prompt = useLoginPrompt();
  return (trigger: LoginTrigger, action: () => void) => {
    if (status === 'user') action();
    else prompt(trigger);
  };
}
