-- Persist whether expose requested an explicit host port.
-- 0 means automatic allocation from the operator pool.

ALTER TABLE service_exposures
ADD COLUMN requested_host_port INTEGER NOT NULL DEFAULT 0
CHECK (requested_host_port >= 0 AND requested_host_port < 65536);
