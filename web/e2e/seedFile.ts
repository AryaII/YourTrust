import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

/**
 * The users of `make seed-reviewers` (reviewers and arbitrators in one domain, server/cmd/worker/seed_reviewers.go),
 * for the arbitration spec. Their passwords are new on every seed run and must never reach the chat, a log that is
 * passed on, or the repository, so nobody copies them: the host writes the command's output straight into a file
 * that git ignores (`.data/` in the root `.gitignore`), and the spec reads it:
 *
 *     mkdir -p web/e2e/.data && (umask 077; make -s seed-reviewers > web/e2e/.data/seed-reviewers.txt)
 *
 * Nothing here prints the file or a password: every error names only what is missing and how many lines were read.
 */
export const SEED_FILE = resolve(dirname(fileURLToPath(import.meta.url)), '.data/seed-reviewers.txt');

/** The command for the owner, as it appears in every error message. */
export const SEED_COMMAND =
  'mkdir -p web/e2e/.data && (umask 077; make -s seed-reviewers > web/e2e/.data/seed-reviewers.txt)';

export interface SeededUser {
  id: string;
  nickname: string;
  email: string;
  password: string;
}

export interface SeedFile {
  /** The domain code the users are arbitrators in (`technology` unless the seed ran with `DOMAIN=…`). */
  domain: string;
  users: SeededUser[];
}

const TITLE = /^seed-reviewers: \d+ reviewers and arbitrators in domain ([a-z_]+)\b/;
const COLUMNS = ['nickname', 'email', 'password', 'user_id', 'reputation', 'reviews'];
const ULID = /^[0-9A-HJKMNP-TV-Z]{26}$/;

/**
 * Reads the seed command's standard output: the title line (with the domain), the column line, then one line per
 * user (tabwriter columns, no value holds a space). Other lines (logs of the run) are ignored. Throws when the title,
 * the column line or at least `min` users are missing; the message never quotes the file.
 */
export function parseSeedFile(text: string, min = 3): SeedFile {
  const lines = text.split(/\r?\n/);
  let domain: string | null = null;
  let inTable = false;
  const users: SeededUser[] = [];
  for (const line of lines) {
    const title = TITLE.exec(line.trim());
    if (title) {
      domain = title[1] ?? null;
      inTable = false;
      users.length = 0; // a file with two runs: the last one counts (the earlier passwords are gone)
      continue;
    }
    const cells = line.trim().split(/\s+/);
    if (domain !== null && cells.join(' ') === COLUMNS.join(' ')) {
      inTable = true;
      continue;
    }
    if (!inTable || cells.length !== COLUMNS.length) continue;
    const [nickname, email, password, id] = cells as [string, string, string, string];
    if (!ULID.test(id) || !email.includes('@')) continue;
    users.push({ id, nickname, email, password });
  }
  if (domain === null)
    throw new Error(
      `no "seed-reviewers: … in domain …" line in ${lines.length} lines: the file is not the output of make seed-reviewers`,
    );
  if (users.length < min)
    throw new Error(
      `the seed output lists ${users.length} users, the spec needs at least ${min}: run the seed command again`,
    );
  return { domain, users };
}

/** Reads `SEED_FILE`; when it is missing, says which command writes it. */
export function readSeedFile(): SeedFile {
  let text: string;
  try {
    text = readFileSync(SEED_FILE, 'utf8');
  } catch {
    throw new Error(
      `no seeded arbitrators: ${SEED_FILE} is missing. On the host, at the root of the clone, run: ${SEED_COMMAND}`,
    );
  }
  try {
    return parseSeedFile(text);
  } catch (e) {
    throw new Error(
      `${SEED_FILE}: ${e instanceof Error ? e.message : 'unreadable'}. Write it again with: ${SEED_COMMAND}`,
    );
  }
}
