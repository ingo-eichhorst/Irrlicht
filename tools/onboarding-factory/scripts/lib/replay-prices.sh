#!/usr/bin/env bash
# replay-prices.sh — the price list a staged run is replayed with. Source it.
#
# The committed snapshot decides every model it has: the replay goldens are
# priced from it, so `of record check` and `of record verify` agree (#2229). A
# model released after the snapshot has no price there, and a run on it would be
# red on `cost_usd` although Irrlicht showed a cost (#2233). Such a model gets
# its price from this host's list, the file the recording daemon prices from
# (cachePath in core/pkg/capacity/remote.go). A model that neither list has
# still costs 0 and is still red: then the user sees no cost either.
#
# Before a run on such a model is promoted, its price has to go into the
# snapshot, because the golden is priced from the snapshot alone.

# has_prices <file> — the file is a price list with at least one model.
has_prices() { jq -e '.config.models | length > 0' "$1" >/dev/null 2>&1; }

# write_replay_prices <repo-root> <out> — non-zero when the snapshot is unusable.
# Without a usable host list the snapshot is used as it is, and stderr says so.
write_replay_prices() {
  local snapshot="$1/tools/onboarding-factory/cmd/replay/testdata/model-capacity-cache.json"
  local host="${IRRLICHT_MODEL_CAPACITY_CACHE:-$HOME/.local/share/irrlicht/model-capacity-cache.json}"
  if ! has_prices "$snapshot"; then
    echo "replay prices: no prices in $snapshot" >&2
    return 1
  fi
  if ! has_prices "$host"; then
    echo "replay prices: no usable price list on this host ($host); a model newer than the committed snapshot will cost 0" >&2
    cp "$snapshot" "$2"
    return
  fi
  jq -s '.[1].config.models as $newer | .[0] | .config.models = ($newer + .config.models)' "$snapshot" "$host" >"$2"
}
