-- name: ResolveSession :one
SELECT u.id, u.role, u.must_change_password FROM auth_sessions s JOIN users u ON s.user_id=u.id
WHERE s.token_hash=? AND s.expires_at>? AND s.revoked_at IS NULL AND u.status='ACTIVE';
