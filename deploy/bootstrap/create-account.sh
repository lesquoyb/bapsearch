set -eu
umask 077
target=/accounts/users.yml
if [ -e "$target" ]; then
  echo 'An account file already exists. This command only creates the first account.' >&2
  exit 1
fi
printf 'Username: '
IFS= read -r username
case "$username" in
  ''|*[!A-Za-z0-9._-]*) echo 'Use letters, digits, dots, underscores or hyphens.' >&2; exit 1 ;;
esac
printf 'Email: '
IFS= read -r email
case "$email" in
  *[!A-Za-z0-9@._+%-]*) echo 'Enter a valid email address.' >&2; exit 1 ;;
  *@*.*) ;;
  *) echo 'Enter a valid email address.' >&2; exit 1 ;;
esac
printf 'Paste the Argon2id digest (without "Digest: "): '
IFS= read -r digest
if ! printf '%s\n' "$digest" | grep -Eq '^\$argon2id\$v=19\$m=[0-9]+,t=[0-9]+,p=[0-9]+\$[A-Za-z0-9+/]+\$[A-Za-z0-9+/]+$'; then
  echo 'Expected the Argon2id digest produced by Authelia.' >&2
  exit 1
fi
tmp=$(mktemp /accounts/.new-account.XXXXXX)
trap 'rm -f "$tmp"' EXIT
printf "users:\n  '%s':\n    displayname: '%s'\n    password: '%s'\n    email: '%s'\n    groups: []\n" \
  "$username" "$username" "$digest" "$email" > "$tmp"
ln "$tmp" "$target"
echo 'Initial account created. Authelia will now start.'
