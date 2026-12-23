import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

// Volumes end to end: create one from the list, attach it to a running VM, read its device path on the
// VM's Volumes tab, detach it and delete it. The VM is made through the API to keep the test short.
const project = "platform";
const suffix = String(Date.now() % 100000);
const vmName = `e2e-volvm-${suffix}`;
const volumeName = `e2e-vol-${suffix}`;
let vmId = "";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  // Clean up after a failure: detach and delete the volume, then the VM.
  const volumes = (await (await request.get(`/api/v1/projects/${project}/volumes`)).json()).data ?? [];
  for (const volume of volumes.filter((v: { name: string }) => v.name === volumeName)) {
    await request.post(`/api/v1/projects/${project}/volumes/${volume.id}/detach`);
    await request.delete(`/api/v1/projects/${project}/volumes/${volume.id}`);
  }
  if (vmId) {
    await request.delete(`/api/v1/projects/${project}/vms/${vmId}`);
  }
});

async function openVolume(page: Page) {
  await page.goto(`/projects/${project}/volumes`);
  await page.getByRole("link", { name: volumeName, exact: true }).click();
  await expect(page.getByRole("heading", { name: volumeName })).toBeVisible();
}

test("create, attach, detach and delete a volume", async ({ page, request }) => {
  const created = await request.post(`/api/v1/projects/${project}/vms`, {
    data: { name: vmName, imageId: "platform-cirros", machineTypeId: "small" },
  });
  expect(created.ok()).toBeTruthy();
  vmId = (await created.json()).data.id;

  // Create from the list, without a VM.
  await page.goto(`/projects/${project}`);
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "볼륨" }).click();
  await expect(page.getByRole("heading", { name: "볼륨", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "볼륨 만들기" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("이름").fill(volumeName);
  await dialog.getByLabel("크기 (GiB)").fill("1");
  await dialog.getByRole("button", { name: "만들기", exact: true }).click();
  await expect(page.getByRole("heading", { name: volumeName })).toBeVisible();
  await expect(page.getByText("사용 가능").first()).toBeVisible({ timeout: 5 * 60 * 1000 });

  // Delete is refused while attached; attach to the VM once it runs.
  await expect
    .poll(async () => (await (await request.get(`/api/v1/projects/${project}/vms`)).json()).data.find((v: { id: string }) => v.id === vmId)?.status, {
      timeout: 5 * 60 * 1000,
    })
    .toBe("Running");
  await page.reload();
  await page.getByRole("button", { name: "가상 머신에 붙이기" }).click();
  const attach = page.getByRole("dialog");
  await attach.getByLabel("가상 머신").selectOption(vmId);
  await attach.getByRole("button", { name: "붙이기", exact: true }).click();
  await expect(attach).toBeHidden();
  await expect(page.getByRole("button", { name: "삭제" })).toBeDisabled();
  await expect(page.getByText("사용 중").first()).toBeVisible({ timeout: 3 * 60 * 1000 });

  // The VM's Volumes tab lists it with its guest device path and the mount guide.
  await page.getByRole("link", { name: vmName }).first().click();
  await expect(page.getByRole("tab", { name: "볼륨" })).toHaveAttribute("aria-selected", "true");
  const row = page.getByRole("row", { name: new RegExp(volumeName) });
  await expect(row).toContainText("/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_kv-");
  // The guide starts collapsed and never formats a disk that already has a file system.
  await expect(page.getByTestId("mount-guide")).toHaveCount(0);
  await page.getByRole("button", { name: /새 볼륨 쓰는 방법/ }).click();
  const guide = page.getByTestId("mount-guide");
  await expect(guide).toContainText(`sudo mount /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_kv-`);
  await expect(guide).toContainText("sudo blkid /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_kv-");
  await expect(guide).toContainText("|| sudo mkfs.ext4");

  // Detach from the tab, with the unmount warning.
  await row.getByRole("button", { name: "떼기" }).click();
  const detach = page.getByRole("dialog");
  await expect(detach).toContainText("게스트 안에서 먼저 언마운트하세요");
  await detach.getByRole("button", { name: "떼기", exact: true }).click();
  await expect(detach).toBeHidden();
  await expect(page.getByRole("row", { name: new RegExp(volumeName) })).toHaveCount(0);

  // Delete it from the list once it is available again.
  await openVolume(page);
  await expect(page.getByText("사용 가능").first()).toBeVisible({ timeout: 3 * 60 * 1000 });
  await page.getByRole("button", { name: "삭제" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "삭제", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/projects/${project}/volumes$`));
  await expect(page.getByRole("link", { name: volumeName, exact: true })).toHaveCount(0);
});
