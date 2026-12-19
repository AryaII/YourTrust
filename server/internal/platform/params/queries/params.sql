-- name: GetParam :one
SELECT value FROM config_params WHERE key = $1;
