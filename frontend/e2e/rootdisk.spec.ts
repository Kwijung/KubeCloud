import { expect, test } from "@playwright/test";
import type { APIRequestContext } from "@playwright/test";

// Snapshots of a VM's root disk: the VM is made and stopped through the API, the snapshot and the revert run
// from the VM's snapshots tab, and a volume is made from the snapshot on the snapshot's page.
const project = "platform";
const suffix = String(Date.now() % 100000);
const vmName = `e2e-root-${suffix}`;
const snapName = `e2e-rootsnap-${suffix}`;
const restoreName = `e2e-rootvol-${suffix}`;
let vmId = "";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  if (vmId) {
    await request.delete(`/api/v1/projects/${project}/vms/${vmId}/revert`);
  }
  const volumes = (await (await request.get(`/api/v1/projects/${project}/volumes`)).json()).data ?? [];
  for (const v of volumes.filter((v: { name: string }) => v.name === restoreName)) {
    await request.delete(`/api/v1/projects/${project}/volumes/${v.id}`);
  }
  if (vmId) {
    await request.delete(`/api/v1/projects/${project}/vms/${vmId}`);
  }
  const snapshots = (await (await request.get(`/api/v1/projects/${project}/snapshots`)).json()).data ?? [];
  for (const s of snapshots.filter((s: { name: string }) => s.name === snapName)) {
    await request.delete(`/api/v1/projects/${project}/snapshots/${s.id}`);
  }
});

// stopped waits until the VM is stopped and its VMI is gone: the list says Stopped a moment before, and a
// snapshot or revert is refused until then.
async function stopped(request: APIRequestContext) {
  await expect.poll(async () => (await vm(request))?.status, { timeout: 3 * 60 * 1000 }).toBe("Stopped");
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/vms/${vmId}`)).json()).data.vmiPhase ?? "", { timeout: 2 * 60 * 1000 })
    .toBe("");
}

async function vm(request: APIRequestContext) {
  return (await (await request.get(`/api/v1/projects/${project}/vms`)).json()).data.find((v: { id: string }) => v.id === vmId);
}

test("snapshot a VM's root disk, revert to it and make a volume from it", async ({ page, request }) => {
  test.setTimeout(20 * 60 * 1000);
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(health.snapshots !== true, "the cluster does not serve snapshots");

  const created = await request.post(`/api/v1/projects/${project}/vms`, {
    data: { name: vmName, imageId: "platform-cirros", machineTypeId: "small", cloudInit: { username: "cirros", password: "gocubsgo" } },
  });
  expect(created.ok()).toBeTruthy();
  vmId = (await created.json()).data.id;
  await expect.poll(async () => (await vm(request))?.status, { timeout: 8 * 60 * 1000 }).toBe("Running");

  // While it runs, both actions are refused with the reason.
  await page.goto(`/projects/${project}/vms/${vmId}/snapshots`);
  await expect(page.getByRole("heading", { name: vmName })).toBeVisible();
  await expect(page.getByRole("button", { name: "스냅샷 뜨기" })).toBeDisabled();
  await expect(page.getByText("가상 머신을 중지한 뒤 할 수 있습니다").first()).toBeVisible();

  expect((await request.post(`/api/v1/projects/${project}/vms/${vmId}/stop`)).ok()).toBeTruthy();
  await stopped(request);

  // Take the snapshot from the tab.
  await page.reload();
  await page.getByRole("button", { name: "스냅샷 뜨기" }).click();
  const take = page.getByRole("dialog");
  await expect(take).toContainText("루트 디스크 스냅샷 뜨기");
  await take.getByLabel("이름").fill(snapName);
  await take.getByRole("button", { name: "스냅샷 뜨기" }).click();
  await expect(take).toBeHidden();
  const snapshots = (await (await request.get(`/api/v1/projects/${project}/snapshots`)).json()).data;
  const snap = snapshots.find((s: { name: string }) => s.name === snapName);
  expect(snap.source).toBe("rootdisk");
  expect(snap.vmId).toBe(vmId);
  // Starting the VM waits for the copy.
  const early = await request.post(`/api/v1/projects/${project}/vms/${vmId}/start`);
  if (early.status() !== 202) {
    expect(early.status()).toBe(409);
  }
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/snapshots/${snap.id}`)).json()).data.status, { timeout: 8 * 60 * 1000 })
    .toBe("Ready");
  if (early.status() === 202) {
    // The copy was already done; stop it again for the revert.
    await request.post(`/api/v1/projects/${project}/vms/${vmId}/stop`);
    await stopped(request);
  }

  // The snapshot list names the VM as the source.
  await page.goto(`/projects/${project}/snapshots`);
  await expect(page.getByRole("row", { name: new RegExp(snapName) })).toContainText(`${vmName} · 루트 디스크`);

  // Revert from the tab.
  await page.goto(`/projects/${project}/vms/${vmId}/snapshots`);
  await page.getByRole("button", { name: "스냅샷으로 되돌리기" }).click();
  const revert = page.getByRole("dialog");
  await expect(revert.getByLabel("스냅샷")).toHaveValue(snap.id);
  await expect(revert).toContainText("루트 디스크에");
  await revert.getByRole("button", { name: "되돌리기", exact: true }).click();
  await expect(revert).toBeHidden();
  await expect(page.getByText("되돌리는 중").first()).toBeVisible();
  expect((await request.delete(`/api/v1/projects/${project}/snapshots/${snap.id}`)).status()).toBe(409);
  expect((await request.post(`/api/v1/projects/${project}/vms/${vmId}/start`)).status()).toBe(409);
  await expect.poll(async () => (await vm(request))?.status, { timeout: 8 * 60 * 1000 }).toBe("Stopped");
  const after = await vm(request);
  expect(after.revertingTo ?? "").toBe("");
  expect(after.revertError ?? "").toBe("");

  // The reverted VM boots.
  expect((await request.post(`/api/v1/projects/${project}/vms/${vmId}/start`)).ok()).toBeTruthy();
  await expect.poll(async () => (await vm(request))?.status, { timeout: 5 * 60 * 1000 }).toBe("Running");

  // A volume from the root disk snapshot has the root disk's size.
  await page.goto(`/projects/${project}/snapshots/${snap.id}`);
  await page.getByRole("button", { name: "이 스냅샷으로 볼륨 만들기" }).click();
  const restore = page.getByRole("dialog");
  await restore.getByLabel("이름").fill(restoreName);
  await restore.getByRole("button", { name: "만들기", exact: true }).click();
  await expect(page.getByRole("heading", { name: restoreName })).toBeVisible();
  const restoredId = new URL(page.url()).pathname.split("/").pop();
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/volumes/${restoredId}`)).json()).data.status, { timeout: 8 * 60 * 1000 })
    .toBe("Available");
  const restored = (await (await request.get(`/api/v1/projects/${project}/volumes/${restoredId}`)).json()).data;
  expect(restored.sizeBytes).toBe(snap.sizeBytes);
});
