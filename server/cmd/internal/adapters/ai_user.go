package adapters

// AIUserID is UTrust AI, the one user with kind='ai' (migration 0017, docs/conventions.md §1). Code that needs it
// (the verify part of the ai-result-handler, FR-BT-11) takes this constant; no module looks the AI user up by kind.
const AIUserID = "0000000000000000000000YTA1"
