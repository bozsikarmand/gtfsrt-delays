/**
 * Writes the reference output of the TypeScript collector (budapest-transit-delays-v3)
 * for a set of feeds, so that the Go port can be checked against it.
 *
 *   KFG_SRC=/path/to/budapest-transit-delays-v3/apps/collector/src \
 *     npx tsx tools/parity/golden.mts TU.pb VP.pb ALERTS.pb [STOP_TIMES.bin] > golden.json
 *
 * STOP_TIMES.bin is the collector's static artifact for the feed's service date; with it,
 * each pending trip also gets the delay the TypeScript resolver works out.
 *
 * The decoder runs without sampling (mod 1): the Go port decodes every entity.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const src = process.env.KFG_SRC;
if (!src) throw new Error('set KFG_SRC to the collector source directory');
const { decodeFeed } = await import(pathToFileURL(join(src, 'gtfsrt.ts')).href);
const { MinuteAccumulator } = await import(pathToFileURL(join(src, 'aggregate.ts')).href);

const [tu, vp, al, artifact] = process.argv.slice(2);
const resolver = artifact ? await import(pathToFileURL(join(src, 'resolver.ts')).href) : null;
const acc = new MinuteAccumulator();
const counts: Record<string, number> = {};
for (const [name, path] of [['trip_updates', tu], ['vehicle_positions', vp], ['alerts', al]] as const) {
  if (!path) continue;
  const r = decodeFeed(new Uint8Array(readFileSync(path)), {
    onTripUpdate: (rec: unknown) => acc.addTripUpdate(rec),
    onVehiclePosition: (rec: unknown) => acc.addVehiclePosition(rec),
    onAlert: (rec: unknown) => acc.addAlert(rec),
  });
  counts[name] = r.entities;
}

process.stdout.write(
  JSON.stringify(
    {
      entities: counts,
      trip_updates: acc.tripUpdateCount,
      vehicles: acc.vehicleCount,
      lines: acc.linesCompact(),
      top_stops: acc.topStopsJson(),
      pending: acc.pendingList().map((p: { t: string; r: string; d: string; s: number | null; e: number }) => {
        let resolved: number | null = null;
        if (resolver) {
          // resolveHour applies the same lookup and the same -300..10800 s window
          const lookup = resolver.StaticLookup.parse(readFileSync(artifact).buffer);
          const r = resolver.resolveHour(lookup, [p], resolver.budapestMidnightUtc);
          resolved = r.delays.length > 0 ? r.delays[0].delay : null;
        }
        return { trip: p.t, route: p.r, date: p.d, seq: p.s, est: p.e, resolved };
      }),
      alerts: acc.alertRecords.map((a: { routes: string[]; header: string }) => ({ routes: a.routes, header: a.header })),
    },
    null,
    1,
  ) + '\n',
);
