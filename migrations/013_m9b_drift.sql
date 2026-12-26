-- M9b: the last verified firewall ruleset (ADR-0008 18.7). The boot id says
-- whether damage happened while aicd was down in this boot.
CREATE TABLE firewall_verification (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  boot_id TEXT NOT NULL,
  operational_digest TEXT NOT NULL,
  quarantine_digest TEXT NOT NULL,
  verified_at TEXT NOT NULL
);
