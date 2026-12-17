set -eu
umask 077
for secret in storage session jwt; do
  path="/secrets/$secret"
  if [ -e "$path" ]; then
    if [ ! -s "$path" ]; then
      echo "Authelia secret file is empty: $path" >&2
      exit 1
    fi
    continue
  fi
  if [ "$secret" = storage ] && [ -s /data/db.sqlite3 ]; then
    echo 'Existing Authelia database. Restore its original storage key before starting.' >&2
    exit 1
  fi
  value=$(od -An -v -tx1 -N 64 /dev/urandom | tr -d '[:space:]')
  [ "${#value}" -eq 128 ] || exit 1
  tmp=$(mktemp /secrets/.new-secret.XXXXXX)
  printf '%s' "$value" > "$tmp"
  mv "$tmp" "$path"
done
if [ ! -s /accounts/users.yml ]; then
  echo 'Waiting for initial account. Open the Portainer console and run /bin/sh /bootstrap/create-account.sh.'
  until [ -s /accounts/users.yml ]; do sleep 2; done
fi
exec /app/entrypoint.sh --config /bootstrap/configuration.yml
