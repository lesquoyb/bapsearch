set -eu
umask 022

publish() {
  temporary=$(mktemp /bootstrap/.config.XXXXXX)
  cat > "$temporary"
  chmod 0444 "$temporary"
  mv -f "$temporary" "/bootstrap/$1"
}

preset=${RERANKER_HF_REPO:?set the reranker Hugging Face model reference}
if ! printf '%s' "$preset" | grep -Eq '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+(:[A-Za-z0-9._-]+)?$' ||
   [ "$(printf '%s' "$preset" | wc -l)" -ne 0 ]; then
  echo 'The reranker preset must be a Hugging Face repository with an optional quantization.' >&2
  exit 1
fi

sed 's|/config/users\.yml|/accounts/users.yml|' authelia.yml | publish configuration.yml
publish start-authelia.sh < start-authelia.sh
publish create-account.sh < create-account.sh
publish bapsearch.toml < bapsearch.toml
publish searxng.yml < searxng.yml
printf '[%s]\nhf-repo = %s\nload-on-startup = true\n' "$preset" "$preset" | publish llama-reranker.ini
echo 'Stack configuration written to the shared Docker volume.'
