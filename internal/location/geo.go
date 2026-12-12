package location

import (
	"cmp"
	"slices"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/valkeyx"
)

// geoWrite describes the members written by one Valkey command.
type geoWrite struct {
	key     string
	members int
}

// lastByEntity keeps only the last item of each entity (the batch is in
// offset order, so the last one is the current position).
func lastByEntity(items []decodedItem) []decodedItem {
	index := make(map[string]int, len(items))
	last := make([]decodedItem, 0, len(items))
	for _, it := range items {
		if i, ok := index[it.EntityID]; ok {
			last[i] = it
			continue
		}
		index[it.EntityID] = len(last)
		last = append(last, it)
	}
	return last
}

// byKind filters items by kind and sorts them by entity_id for deterministic
// command output.
func byKind(items []decodedItem, kind events.EntityKind) []decodedItem {
	out := make([]decodedItem, 0, len(items))
	for _, it := range items {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b decodedItem) int { return cmp.Compare(a.EntityID, b.EntityID) })
	return out
}

// buildGeoCommands assembles one pipeline for a partition batch: a single
// GEOADD per GEO key and a single ZADD GT for drivers:last_seen, each with all
// its members. GEOADD takes longitude before latitude (valkey.md).
func buildGeoCommands(b valkey.Builder, items []decodedItem) ([]valkey.Completed, []geoWrite) {
	last := lastByEntity(items)
	var cmds []valkey.Completed
	var writes []geoWrite

	if drivers := byKind(last, events.KindDriver); len(drivers) > 0 {
		geoadd := b.Geoadd().Key(valkeyx.KeyDriversAll).LongitudeLatitudeMember()
		zadd := b.Zadd().Key(valkeyx.KeyDriversLastSeen).Gt().ScoreMember()
		for _, it := range drivers {
			geoadd = geoadd.LongitudeLatitudeMember(it.Lng, it.Lat, it.member)
			zadd = zadd.ScoreMember(float64(it.SentAtMs), it.member)
		}
		cmds = append(cmds, geoadd.Build(), zadd.Build())
		writes = append(writes,
			geoWrite{key: valkeyx.KeyDriversAll, members: len(drivers)},
			geoWrite{key: valkeyx.KeyDriversLastSeen, members: len(drivers)},
		)
	}

	if passengers := byKind(last, events.KindPassenger); len(passengers) > 0 {
		geoadd := b.Geoadd().Key(valkeyx.KeyPassengersAll).LongitudeLatitudeMember()
		for _, it := range passengers {
			geoadd = geoadd.LongitudeLatitudeMember(it.Lng, it.Lat, it.member)
		}
		cmds = append(cmds, geoadd.Build())
		writes = append(writes, geoWrite{key: valkeyx.KeyPassengersAll, members: len(passengers)})
	}

	return cmds, writes
}
