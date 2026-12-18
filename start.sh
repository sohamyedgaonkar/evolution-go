#!/bin/sh
set -e
export SERVER_PORT="${PORT:-8080}"
if [ -n "$DATABASE_URL" ]; then
  export POSTGRES_AUTH_DB="${POSTGRES_AUTH_DB:-$DATABASE_URL}"
  export POSTGRES_USERS_DB="${POSTGRES_USERS_DB:-$DATABASE_URL}"
fi
if [ -n "$POSTGRES_USERS_DB" ] && [ -n "$GLOBAL_API_KEY" ]; then
  exec /app/server
fi
while true; do
  printf 'HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 39\r\nConnection: close\r\n\r\nEvolution Go waiting for env vars.\n' | nc -l -p "$SERVER_PORT" >/dev/null 2>&1 || true
done