import { request } from "@playwright/test";
import type { FullConfig } from "@playwright/test";

// In test-results, which is not committed.
export const SESSION_FILE = "test-results/session.json";

// The tests start logged in as FJORD_E2E_USER, an admin.
export default async function login(config: FullConfig) {
  const api = await request.newContext({ baseURL: config.projects[0].use.baseURL });
  const response = await api.post("/api/v1/auth/login", {
    data: { id: process.env.FJORD_E2E_USER, password: process.env.FJORD_E2E_PASSWORD ?? "" },
  });
  const me = (await response.json()) as { data?: { role: string; mustChangePassword: boolean } };
  if (me.data?.role !== "admin" || me.data.mustChangePassword) {
    throw new Error(`FJORD_E2E_USER must be an admin who has changed the temporary password: ${response.status()} ${JSON.stringify(me)}`);
  }
  await api.storageState({ path: SESSION_FILE });
  await api.dispose();
}
