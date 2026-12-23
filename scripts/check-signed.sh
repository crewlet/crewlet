#!/usr/bin/env bash
#
# check-signed.sh — fail unless the registry lists both the signature and the
# build provenance of an image just signed and attested.
#
#   scripts/check-signed.sh <image@digest>
#
# GHCR has no referrers API, so cosign and actions/attest share one list, the
# tag sha256-<digest>: each reads it, adds its entry and writes it back whole.
# Both take "not found" for "no list yet", so a registry that does not show the
# list a moment after cosign wrote it has the attestation written over the
# signature, with no step red.
#
# BOTH ARE LOOKED FOR IN ONE READ OF THE LIST. Asking for each in a read of its
# own can pass on a list that lost one: the registry may answer the two reads
# with different copies, and an older copy still holds the signature. The list
# without one of them may be an older copy too, so run this under retry.sh.
#
# `cosign verify` does not stand in for this: it passes on any entry the
# expected workflow signed for the digest, the provenance alone included.
#
# crewlet/crewlet and crewlet/crewlet-operator hold this same file: change both.
set -euo pipefail

if [ "$#" -ne 1 ]; then
	echo "usage: check-signed.sh <image@digest>" >&2
	exit 2
fi
image="${1%@*}" digest="${1##*@}"

# raw prints a manifest as the registry holds it, and read_json what the Python
# expression $2 makes of the manifest $1, d.
raw() { docker buildx imagetools inspect --raw "$1"; }
read_json() { python3 -I -c "import json, sys; d = json.load(sys.stdin); print($2)" <<<"$1"; }

list="$(raw "$image:${digest/:/-}")"
entries="$(read_json "$list" '"\n".join(m["digest"] for m in d["manifests"])')"
kinds=""
for entry in $entries; do
	manifest="$(raw "$image@$entry")"
	kind="$(read_json "$manifest" '(d.get("annotations") or {}).get("dev.sigstore.bundle.predicateType")')"
	kinds+="$kind "
done
for want in https://sigstore.dev/cosign/sign/v1 https://slsa.dev/provenance/v1; do
	case " $kinds" in
	*" $want "*) ;;
	*)
		echo "the registry's list for $1 holds no $want, only: ${kinds:-nothing}" >&2
		exit 1
		;;
	esac
done
