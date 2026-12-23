---
description: Start or continue the next feature from your Phase 1 brief (one feature, one PR, then stop)
argument-hint: "a1, a2, a3 or a4"
---

You are agent $ARGUMENTS. If that is empty, stop and ask the owner which agent you are.

1. Read AGENTS.md in full, then docs/phase1-$ARGUMENTS-brief.md. If the brief has an "Update (owner, ...)" section, read it first: it overrides older text.
2. Run git fetch origin. Make sure you are on your own agent branch and that it contains the latest origin/main (merge it in if it does not: never rebase, you may not force-push). Never work on main.
3. Follow the start-of-session checklist (AGENTS.md section 1), then pick exactly ONE feature with "passes": false in docs/features.json, in the order the brief gives.
4. Build it to the definition of done (AGENTS.md section 6) and obey the hard rules (AGENTS.md section 8).
5. Do the review that AGENTS.md section 2, rule 10 requires and fix or answer its findings. Then run git fetch origin and merge origin/main into your branch again, and re-run the tests you touched. Before you push, run `git branch --show-current` (it must be your agent branch, never main) and `git diff --stat origin/main...HEAD` (it must list the files of this feature: an empty result means your commits are on another branch, so stop and tell the owner). Then write the bilingual final report (section 9) with the English PR title on its first line, and open the pull request as section 9 says.
6. Stop. Do not start another feature until the owner says the pull request is merged. When the owner says so, run this command again.
