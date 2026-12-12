-- Minimal sqlc model for the shared session projection. DDL is owned by baseline/.
CREATE TABLE users(id text PRIMARY KEY, role text NOT NULL, status text NOT NULL, must_change_password integer NOT NULL);
CREATE TABLE auth_sessions(token_hash text PRIMARY KEY, user_id text NOT NULL, expires_at bigint NOT NULL, revoked_at bigint);
