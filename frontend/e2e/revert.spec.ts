import { expect, test } from "@playwright/test";
import type { APIRequestContext } from "@playwright/test";

// Reverting a volume to its snapshot: the volume and a ready snapshot are made through the API, the revert
// runs from the volume's page.
const project = "platform";
const suffix = String(Date.now() % 100000);
const volumeName = `e2e-revert-${suffix}`;
const snapName = `e2e-revsnap-${suffix}`;

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  const snapshots = (await (await request.get(`/api/v1/projects/${project}/snapshots`)).json()).data ?? [];
  const volumes = (await (await request.get(`/api/v1/projects/${project}/volumes`)).json()).data ?? [];
  for (const v of volumes.filter((v: { name: string }) => v.name === volumeName)) {
    await request.delete(`/api/v1/projects/${project}/volumes/${v.id}/revert`);
  }
  for (const s of snapshots.filter((s: { name: string }) => s.name === snapName)) {
    await request.delete(`/api/v1/projects/${project}/snapshots/${s.id}`);
  }
  for (const v of volumes.filter((v: { name: string }) => v.name === volumeName)) {
    await request.delete(`/api/v1/projects/${project}/volumes/${v.id}`);
  }
});

async function volumeStatus(request: APIRequestContext, id: string) {
  return (await (await request.get(`/api/v1/projects/${project}/volumes/${id}`)).json()).data;
}

test("revert a volume to its snapshot", async ({ page, request }) => {
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(health.snapshots !== true, "the cluster does not serve snapshots");

  const created = await request.post(`/api/v1/projects/${project}/volumes`, { data: { name: volumeName, sizeGiB: 1 } });
  expect(created.ok()).toBeTruthy();
  const volumeId = (await created.json()).data.id;
  await expect.poll(async () => (await volumeStatus(request, volumeId)).status, { timeout: 5 * 60 * 1000 }).toBe("Available");
  const snap = await request.post(`/api/v1/projects/${project}/snapshots`, { data: { name: snapName, volumeId } });
  expect(snap.ok()).toBeTruthy();
  const snapId = (await snap.json()).data.id;
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/snapshots/${snapId}`)).json()).data.status, { timeout: 5 * 60 * 1000 })
    .toBe("Ready");

  await page.goto(`/projects/${project}/volumes/${volumeId}`);
  await expect(page.getByRole("heading", { name: volumeName })).toBeVisible();
  await page.getByRole("button", { name: "스냅샷으로 되돌리기" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("스냅샷")).toHaveValue(snapId);
  await expect(dialog).toContainText("이후에 쓴 데이터는 사라집니다");
  await dialog.getByRole("button", { name: "되돌리기", exact: true }).click();
  await expect(dialog).toBeHidden();
  // While it copies the snapshot cannot be deleted and the volume cannot be attached.
  await expect(page.getByText("되돌리는 중").first()).toBeVisible();
  const busyDelete = await request.delete(`/api/v1/projects/${project}/snapshots/${snapId}`);
  expect(busyDelete.status()).toBe(409);
  // The snapshot table also says "사용 가능", so wait on the volume itself.
  await expect.poll(async () => (await volumeStatus(request, volumeId)).status, { timeout: 8 * 60 * 1000 }).toBe("Available");
  await expect(page.getByText("되돌리는 중")).toHaveCount(0, { timeout: 30 * 1000 });
  const after = await volumeStatus(request, volumeId);
  expect(after.revertingTo ?? "").toBe("");
  expect(after.revertError ?? "").toBe("");
});
