import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';

// Advance even when the address later returns to its original value: an old in-flight lease
// and its alerts must never become current after an A → B → A edit.
export function resetAddressProbes(db: Kysely<Database>) {
  return db.updateTable('address_probes').set((eb) => ({
    revision: eb('revision', '+', 1),
    current_json: null,
    next_at: 0,
    lease: null,
    lease_until: 0,
  }));
}

export async function invalidateServerProbes(
  db: Kysely<Database>,
  id: string,
  boundHostChanged: boolean,
) {
  await resetAddressProbes(db)
    .where((eb) =>
      eb.or([
        eb('server_id', '=', id),
        ...(boundHostChanged
          ? [
              eb(
                'address_id',
                'in',
                db.selectFrom('service_addresses').select('id').where('binding_server_id', '=', id),
              ),
            ]
          : []),
      ]),
    )
    .execute();
}
