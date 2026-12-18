#!/bin/sh
set -e
export SERVER_PORT="${PORT:-8080}"
if [ -n "$DATABASE_URL" ]; then
  export POSTGRES_AUTH_DB="${POSTGRES_AUTH_DB:-$DATABASE_URL}"
  export POSTGRES_USERS_DB="${POSTGRES_USERS_DB:-$DATABASE_URL}"
fi
exec /app/server