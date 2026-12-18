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
mkdir -p /tmp/setup && cat > /tmp/setup/index.html <<'HTML'
<!doctype html><html><body><h2>Evolution Go setup</h2><p>Set GLOBAL_API_KEY and Postgres env vars in deployinn, then redeploy.</p></body></html>
HTML
exec busybox httpd -f -p "$SERVER_PORT" -h /tmp/setup