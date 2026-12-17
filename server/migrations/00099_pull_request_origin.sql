-- +goose Up

-- A pull request's code must not become the input of a trusted run. Two facts are
-- needed for that and neither was recorded: whether a modification came from a pull
-- request ("run latest" and schedules pick the newest one), and whether a run
-- descends from one (a downstream run has cause 'upstream', not 'pull_request').
ALTER TABLE modifications
    ADD COLUMN from_pull_request BOOLEAN NOT NULL DEFAULT false;

-- Existing rows: the webhook body is stored as received. One sequential scan, at
-- upgrade only.
UPDATE modifications
SET from_pull_request = true
WHERE payload ? 'pull_request'                      -- GitHub
   OR payload ? 'pullrequest'                       -- Bitbucket
   OR payload->>'object_kind' = 'merge_request';    -- GitLab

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
        WHERE r.cause = 'pull_request' OR m.from_pull_request
    )
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION IF EXISTS run_from_pull_request(UUID);
ALTER TABLE modifications DROP COLUMN from_pull_request;
