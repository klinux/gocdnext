-- name: InsertModification :one
INSERT INTO modifications (
    material_id, revision, branch, author, message, payload, committed_at, from_pull_request
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
)
ON CONFLICT (material_id, revision, branch) DO NOTHING
RETURNING id, material_id, revision, branch, author, message, payload, committed_at, detected_at;

-- name: GetModificationByKey :one
SELECT id, material_id, revision, branch, author, message, payload, committed_at, detected_at, from_pull_request
FROM modifications
WHERE material_id = $1 AND revision = $2 AND branch IS NOT DISTINCT FROM $3
LIMIT 1;

-- name: TrustModification :exec
-- The commit arrived through something other than a pull request (push, poll, HEAD
-- lookup) on the same branch, so it is the project's own code now.
UPDATE modifications SET from_pull_request = false
WHERE id = $1 AND from_pull_request;
