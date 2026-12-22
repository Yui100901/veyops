const assert = require('node:assert/strict');
const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');

// Only initialize the database service. A refusal must happen before any worker starts.
async function check() {
  for (const owner of [undefined, 'go']) {
    if (owner) process.env.DATABASE_MIGRATION_OWNER = owner;
    else delete process.env.DATABASE_MIGRATION_OWNER;
    const legacy = new DatabaseService();
    try {
      await assert.rejects(legacy.onModuleInit(), /Node registry requires standalone Go/);
    } finally {
      await legacy.onApplicationShutdown();
    }
  }
}
check().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
