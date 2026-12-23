#!/bin/sh
set -eu

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
	echo "usage: $0 <sha256:digest> [immutable-reference]" >&2
	exit 2
fi

digest=$1
if ! printf '%s\n' "$digest" | grep -Eq '^sha256:[0-9a-f]{64}$'; then
	echo "invalid image digest: expected sha256:<64 lowercase hex characters>" >&2
	exit 1
fi

if [ "$#" -eq 2 ]; then
	reference=$2
	if ! printf '%s\n' "$reference" | grep -Eq '^registry\.digitalocean\.com/[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9._-]*@sha256:[0-9a-f]{64}$'; then
		echo "invalid immutable image reference: expected registry.digitalocean.com/<registry>/<repository>@sha256:<digest>" >&2
		exit 1
	fi
	if [ "${reference##*@}" != "$digest" ]; then
		echo "immutable image reference does not contain the reported digest" >&2
		exit 1
	fi
fi
