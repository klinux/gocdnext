-- +goose Up

-- A pull request's code must not become the input of a trusted run. Two facts are
-- needed for that and neither was recorded: whether a modification came from a pull
-- request ("run latest" and schedules pick the newest one), and whether a run
-- descends from one (a downstream run has cause 'upstream', not 'pull_request').
ALTER TABLE modifications
    ADD COLUMN from_pull_request BOOLEAN NOT NULL DEFAULT false;

-- Set below for the runs that already descend from a pull request, or whose origin can't
-- be verified. New ones are not created, so nothing else writes it. It is stored because
-- the evidence can go away: removing a pipeline deletes its runs, and a downstream run
-- would look trusted again.
ALTER TABLE runs
    ADD COLUMN from_pull_request BOOLEAN NOT NULL DEFAULT false;

-- Existing rows: the webhook body is stored as received. A commit delivered again keeps
-- its first body, so one that a pull request brought first and the branch confirmed later
-- still has the pull request's. A run started by that later delivery is the proof, and
-- the commit stays trusted. Manual and scheduled runs only pick a commit: no proof.
-- Two sequential scans, at upgrade only.
UPDATE modifications m
SET from_pull_request = true
WHERE (m.payload ? 'pull_request'                      -- GitHub
    OR m.payload ? 'pullrequest'                       -- Bitbucket
    OR m.payload->>'object_kind' = 'merge_request')    -- GitLab
  AND NOT EXISTS (
      SELECT 1 FROM runs r
      WHERE r.cause IN ('webhook', 'poll', 'tag', 'merge_group')
        AND r.cause_detail->>'modification_id' = m.id::text
  );

-- run_from_pull_request follows upstream_run_id to the start of the chain and
-- reports whether any run in it was caused by a pull request, or ran a modification
-- that came from one. Each step is a primary key lookup. The patterns keep a
-- malformed cause_detail from failing the caller. COST tells the planner that a call
-- is not cheap.
-- +goose StatementBegin
CREATE FUNCTION run_from_pull_request(start_id UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE COST 10000 AS $$
    WITH RECURSIVE lineage(id) AS (
        SELECT start_id
        UNION
        SELECT (r.cause_detail->>'upstream_run_id')::uuid
        FROM lineage l
        JOIN runs r ON r.id = l.id
        WHERE r.cause_detail->>'upstream_run_id' ~*
              '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
    )
    SELECT EXISTS (
        SELECT 1
        FROM lineage l
        JOIN runs r ON r.id = l.id
        LEFT JOIN modifications m
               ON m.id = CASE WHEN r.cause_detail->>'modification_id' ~ '^[0-9]{1,18}$'
                              THEN (r.cause_detail->>'modification_id')::bigint END
        WHERE r.cause = 'pull_request' OR r.from_pull_request OR m.from_pull_request
    )
$$;
-- +goose StatementEnd

-- Existing runs whose trigger is gone or was never recorded: an upstream run, or the
-- commit a manual or scheduled run picked. Nothing can show they did not come from a pull
-- request, so they are not trusted. This must come before the next statement, which
-- carries the mark to their descendants.
UPDATE runs r
SET from_pull_request = true
WHERE r.cause <> 'pull_request'
  AND (r.cause = 'upstream' OR r.cause_detail ? 'upstream_run_id')
  AND NOT EXISTS (
      SELECT 1 FROM runs up WHERE up.id::text = lower(r.cause_detail->>'upstream_run_id')
  );

UPDATE runs r
SET from_pull_request = true
WHERE r.cause IN ('manual', 'schedule')
  AND r.cause_detail ? 'modification_id'
  AND NOT EXISTS (
      SELECT 1 FROM modifications m WHERE m.id::text = r.cause_detail->>'modification_id'
  );

-- One call per run that is not itself a pull request run, at upgrade only.
UPDATE runs
SET from_pull_request = true
WHERE cause <> 'pull_request' AND NOT from_pull_request AND run_from_pull_request(id);

-- +goose Down
DROP FUNCTION IF EXISTS run_from_pull_request(UUID);
ALTER TABLE runs DROP COLUMN from_pull_request;
ALTER TABLE modifications DROP COLUMN from_pull_request;
