-- M9b: the last start of each environment (ADR-0011, "A runtime that ends
-- without a stop request"). prior_started_at is Docker's start time read before
-- the start. An unchanged value later proves that the start did not happen.
CREATE TABLE environment_starts (
  environment_id TEXT PRIMARY KEY,
  boot_id TEXT NOT NULL,
  desired_revision INTEGER NOT NULL CHECK (desired_revision >= 1),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  prior_started_at TEXT NOT NULL,
  ended_reason TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  FOREIGN KEY (environment_id) REFERENCES environments(id)
);
