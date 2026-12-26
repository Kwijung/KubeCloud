import { expect, test } from "@playwright/test";
import type { APIRequestContext } from "@playwright/test";

// Making an image from a VM: a CirrOS VM is made and stopped through the API, the image is made from the VM's
// page, and a new VM made from the image boots.
const project = "platform";
const suffix = String(Date.now() % 100000);
const vmName = `e2e-imgsrc-${suffix}`;
const imageName = `e2e-image-${suffix}`;
const copyName = `e2e-imgcopy-${suffix}`;
const vmIds: string[] = [];

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("fjord-language", "ko");
    window.localStorage.setItem("fjord-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  for (const id of vmIds) {
    await request.delete(`/api/v1/projects/${project}/vms/${id}`);
  }
  const images = (await (await request.get(`/api/v1/projects/${project}/images`)).json()).data ?? [];
  const image = images.find((i: { name: string }) => i.name === imageName);
  // The VMs made from the image go first, or the image cannot.
  await expect
    .poll(async () => {
      const vms = (await (await request.get(`/api/v1/projects/${project}/vms`)).json()).data ?? [];
      return vms.filter((v: { id: string }) => vmIds.includes(v.id)).length;
    }, { timeout: 3 * 60 * 1000 })
    .toBe(0);
  if (image) {
    await request.delete(`/api/v1/projects/${project}/images/${image.id}`);
  }
  const snapshots = (await (await request.get(`/api/v1/projects/${project}/snapshots`)).json()).data ?? [];
  for (const s of snapshots.filter((s: { name: string }) => s.name.startsWith(`${imageName}-`) || (image && s.id === image.sourceSnapshotId))) {
    await request.delete(`/api/v1/projects/${project}/snapshots/${s.id}`);
  }
});

async function vmStatus(request: APIRequestContext, id: string) {
  return (await (await request.get(`/api/v1/projects/${project}/vms`)).json()).data.find((v: { id: string }) => v.id === id)?.status;
}

// stopped waits until the VM is stopped and its VMI is gone: a snapshot is refused until then.
async function stopped(request: APIRequestContext, id: string) {
  await expect.poll(async () => vmStatus(request, id), { timeout: 3 * 60 * 1000 }).toBe("Stopped");
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/vms/${id}`)).json()).data.vmiPhase ?? "", { timeout: 2 * 60 * 1000 })
    .toBe("");
}

test("make an image from a stopped VM and boot a VM from it", async ({ page, request }) => {
  test.setTimeout(30 * 60 * 1000);
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(health.snapshots !== true, "the cluster does not serve snapshots");

  const created = await request.post(`/api/v1/projects/${project}/vms`, {
    data: { name: vmName, imageId: "platform-cirros", machineTypeId: "small", cloudInit: { username: "cirros", password: "gocubsgo" } },
  });
  expect(created.ok()).toBeTruthy();
  const vmId = (await created.json()).data.id;
  vmIds.push(vmId);
  await expect.poll(async () => vmStatus(request, vmId), { timeout: 8 * 60 * 1000 }).toBe("Running");

  // Running, "now" is refused with the reason.
  await page.goto(`/projects/${project}/vms/${vmId}`);
  await page.getByRole("button", { name: "이미지로 만들기" }).click();
  let dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("이미지 이름")).toHaveValue(`${vmName}-image`);
  await expect(dialog).toContainText("가상 머신을 중지한 뒤 할 수 있습니다");
  await expect(dialog.getByRole("button", { name: "만들기", exact: true })).toBeDisabled();
  await dialog.getByRole("button", { name: "취소" }).click();

  expect((await request.post(`/api/v1/projects/${project}/vms/${vmId}/stop`)).ok()).toBeTruthy();
  await stopped(request, vmId);

  await page.reload();
  await page.getByRole("button", { name: "이미지로 만들기" }).click();
  dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("시점")).toHaveValue("");
  await dialog.getByLabel("이미지 이름").fill(imageName);
  await dialog.getByRole("button", { name: "만들기", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/projects/${project}/images$`));
  const row = page.getByRole("row", { name: new RegExp(imageName) });
  await expect(row).toContainText("스냅샷");
  await expect(row).toContainText(`${imageName}-`);
  await expect(row).toContainText(`(${vmName})`);

  const images = (await (await request.get(`/api/v1/projects/${project}/images`)).json()).data;
  const image = images.find((i: { name: string }) => i.name === imageName);
  expect(image.sourceKind).toBe("snapshot");
  expect(image.format).toBe("disk");
  await expect
    .poll(async () => {
      const all = (await (await request.get(`/api/v1/projects/${project}/images`)).json()).data;
      const now = all.find((i: { id: string }) => i.id === image.id);
      return now.status === "Failed" ? `Failed: ${now.statusMessage}` : now.status;
    }, { timeout: 15 * 60 * 1000 })
    .toBe("Ready");

  // A VM made from the image boots to a login prompt.
  const copy = await request.post(`/api/v1/projects/${project}/vms`, {
    data: { name: copyName, imageId: image.id, machineTypeId: "small", cloudInit: { username: "cirros", password: "gocubsgo" } },
  });
  expect(copy.ok(), await copy.text()).toBeTruthy();
  const copyId = (await copy.json()).data.id;
  vmIds.push(copyId);
  await expect.poll(async () => vmStatus(request, copyId), { timeout: 8 * 60 * 1000 }).toBe("Running");
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/vms/${copyId}/console/log`)).json()).data?.log ?? "", {
      timeout: 5 * 60 * 1000,
    })
    // The banner CirrOS prints when it has booted (console.spec.ts waits for it too). The "login:" prompt after
    // it ends without a newline, so the boot log may not have it yet.
    .toContain("login as 'cirros'");
});
