import { expect, test } from "@playwright/test";

// Snapshots end to end: take one of a free volume from its page, make a new volume from it, then delete the
// snapshot. The source volume is made through the API to keep the test short.
const project = "platform";
const suffix = String(Date.now() % 100000);
const sourceName = `e2e-snapsrc-${suffix}`;
const snapName = `e2e-snap-${suffix}`;
const restoredName = `e2e-restored-${suffix}`;

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  // Clean up after a failure: the snapshot, then both volumes.
  const snapshots = (await (await request.get(`/api/v1/projects/${project}/snapshots`)).json()).data ?? [];
  for (const s of snapshots.filter((s: { name: string }) => s.name === snapName)) {
    await request.delete(`/api/v1/projects/${project}/snapshots/${s.id}`);
  }
  const volumes = (await (await request.get(`/api/v1/projects/${project}/volumes`)).json()).data ?? [];
  for (const v of volumes.filter((v: { name: string }) => v.name === sourceName || v.name === restoredName)) {
    await request.delete(`/api/v1/projects/${project}/volumes/${v.id}`);
  }
});

test("take a snapshot, make a volume from it and delete it", async ({ page, request }) => {
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(health.snapshots !== true, "the cluster does not serve snapshots");

  const created = await request.post(`/api/v1/projects/${project}/volumes`, { data: { name: sourceName, sizeGiB: 1 } });
  expect(created.ok()).toBeTruthy();
  const sourceId = (await created.json()).data.id;
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/volumes/${sourceId}`)).json()).data.status, { timeout: 5 * 60 * 1000 })
    .toBe("Available");

  // Take it from the volume's page.
  await page.goto(`/projects/${project}/volumes/${sourceId}`);
  await expect(page.getByRole("heading", { name: sourceName })).toBeVisible();
  await page.getByRole("button", { name: "스냅샷 뜨기" }).click();
  const take = page.getByRole("dialog");
  await expect(take).toContainText("뜨는 동안 막히는 것");
  await take.getByLabel("이름").fill(snapName);
  await take.getByRole("button", { name: "스냅샷 뜨기", exact: true }).click();
  await expect(take).toBeHidden();
  const ownRow = page.getByRole("row", { name: new RegExp(snapName) });
  await expect(ownRow).toContainText("사용 가능", { timeout: 5 * 60 * 1000 });

  // The snapshot list, from the side menu.
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "스냅샷" }).click();
  await expect(page.getByRole("heading", { name: "스냅샷", exact: true })).toBeVisible();
  const listRow = page.getByRole("row", { name: new RegExp(snapName) });
  await expect(listRow).toContainText(sourceName);
  await listRow.getByRole("link", { name: snapName }).click();
  await expect(page.getByRole("heading", { name: snapName })).toBeVisible();
  const snapshotUrl = page.url();

  // Make a volume from it: the size is fixed to the source's.
  await page.getByRole("button", { name: "이 스냅샷으로 볼륨 만들기" }).click();
  const restore = page.getByRole("dialog");
  await expect(restore).toContainText("1 GiB");
  await expect(restore).toContainText("원래 볼륨과 같습니다");
  await restore.getByLabel("이름").fill(restoredName);
  await restore.getByRole("button", { name: "만들기", exact: true }).click();
  await expect(page.getByRole("heading", { name: restoredName })).toBeVisible();
  await expect(page.getByText("사용 가능").first()).toBeVisible({ timeout: 8 * 60 * 1000 });

  // Delete the snapshot; the volume made from it stays.
  await page.goto(snapshotUrl);
  await expect(page.getByText(restoredName)).toBeVisible();
  await page.getByRole("button", { name: "삭제" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "삭제", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/projects/${project}/snapshots$`));
  await expect(page.getByRole("link", { name: snapName, exact: true })).toHaveCount(0);
  const volumes = (await (await request.get(`/api/v1/projects/${project}/volumes`)).json()).data;
  expect(volumes.some((v: { name: string }) => v.name === restoredName)).toBeTruthy();
});
