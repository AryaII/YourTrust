/**
 * Contract types. The website and the side panel share one generated file (architecture 3.4): this is a type-only
 * import of `web/src/api/schema.d.ts` (generated from api/openapi.yaml by `npm run gen:api` in web/), so nothing
 * of web/ is bundled and the two clients cannot drift apart.
 */
import type { components, paths } from '../../../web/src/api/schema';

export type { components, paths };
export type Schemas = components['schemas'];
export type ErrorCode = Schemas['ErrorCode'];
export type ApiErrorBody = Schemas['Error'];
export type ClaimSummary = Schemas['ClaimSummary'];
export type Evidence = Schemas['Evidence'];
export type LookupRequest = Schemas['LookupRequest'];
export type LookupResponse = Schemas['LookupResponse'];
export type LookupCandidate = Schemas['LookupCandidate'];
export type TokenPair = Schemas['TokenPair'];
export type UserMe = Schemas['UserMe'];
export type Settings = Schemas['Settings'];
export type SettingsUpdate = Schemas['SettingsUpdate'];
export type Credibility = NonNullable<Schemas['MyVotes']['credibility']>;
