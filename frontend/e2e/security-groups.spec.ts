import { expect, test } from "@playwright/test";
import type { APIRequestContext, Page } from "@playwright/test";

// Security groups and floating IPs end to end: a group with rules, a VM that uses it, a change of the VM's
// groups, and a floating IP attached from the VM and detached and released from the list.
const project = "platform";
const base = `/api/v1/projects/${project}`;
const suffix = String(Date.now() % 100000);
const vpcName = `e2e-sg-${suffix}`;
const groupName = `web-${suffix}`;
const vmName = `e2e-sgvm-${suffix}`;
let networkId = "";
let subnetId = "";
let ownAddress = "";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

async function list<T>(request: APIRequestContext, path: string): Promise<T[]> {
  return (await (await request.get(`${base}/${path}`)).json()).data ?? [];
}

test.afterAll(async ({ request }) => {
  for (const ip of await list<{ id: string; address: string }>(request, "floating-ips")) {
    if (ip.address === ownAddress) {
      await request.delete(`${base}/floating-ips/${ip.id}/target`);
      await request.delete(`${base}/floating-ips/${ip.id}`);
    }
  }
  for (const vm of await list<{ id: string; name: string }>(request, "vms")) {
    if (vm.name === vmName) {
      await request.delete(`${base}/vms/${vm.id}`);
    }
  }
  if (networkId) {
    // The subnet can go once the VM's address is free.
    await expect
      .poll(async () => !subnetId || [204, 404].includes((await request.delete(`${base}/networks/${networkId}/subnets/${subnetId}`)).status()), {
        timeout: 3 * 60 * 1000,
        intervals: [5000],
      })
      .toBeTruthy();
    // The VPC can go once the VM has shut down.
    await expect
      .poll(async () => (await request.delete(`${base}/networks/${networkId}`)).status(), { timeout: 3 * 60 * 1000, intervals: [3000] })
      .toBe(204);
  }
});

const shot = (page: Page, name: string) => (process.env.KLOUDIA_SHOTS ? page.screenshot({ path: `${process.env.KLOUDIA_SHOTS}/${name}.png` }) : undefined);

test("security groups and floating IPs", async ({ page, request }) => {
  const network = await request.post(`${base}/networks`, { data: { name: vpcName, cidr: `10.${112 + (Number(suffix) % 38)}.0.0/16` } });
  expect(network.ok()).toBeTruthy();
  const vpc = (await network.json()).data;
  networkId = vpc.id;
  const subnet = await request.post(`${base}/networks/${networkId}/subnets`, {
    data: { name: "pub", cidr: vpc.cidr.replace(".0.0/16", ".1.0/24"), type: "public" },
  });
  expect(subnet.ok()).toBeTruthy();
  subnetId = (await subnet.json()).data.id;

  // The list has the VPC's default group, which cannot be picked.
  await page.goto(`/projects/${project}`);
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "보안 그룹" }).click();
  await expect(page.getByRole("checkbox", { name: `${vpcName} default 선택` })).toBeDisabled();

  // Create a group.
  await page.getByRole("button", { name: "보안 그룹 만들기" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("이름").fill(groupName);
  await dialog.getByLabel("VPC").selectOption(networkId);
  await dialog.getByLabel("설명").fill("HTTP 공개");
  await shot(page, "sg-create");
  await dialog.getByRole("button", { name: "만들기", exact: true }).click();
  await expect(page.getByRole("heading", { name: groupName, exact: true })).toBeVisible();

  // Add several rules at once: a service, a single address, and a port range from a peer group.
  const addRule = page.getByRole("button", { name: "규칙 추가" });
  const field = (n: number, name: string) => page.getByLabel(`${n}번째 규칙 ${name}`, { exact: true });
  const submit = page.getByRole("button", { name: /^규칙 \d+개 추가$/ });
  const addRow = page.getByRole("button", { name: "줄 추가" });
  await addRule.click();
  await expect(page.getByRole("heading", { name: "인바운드 규칙 추가" })).toBeVisible();
  await expect(submit).toBeDisabled();
  await expect(page.getByRole("button", { name: "1번째 규칙 빼기" })).toBeDisabled();
  await field(1, "서비스").selectOption({ label: "SSH" });
  await field(1, "상대 종류").selectOption({ label: "모든 주소" });
  await expect(page.getByText("모든 주소에 SSH 접속이 열립니다")).toBeVisible();
  await field(1, "서비스").selectOption({ label: "HTTP" });
  await expect(page.getByText("모든 주소에 SSH 접속이 열립니다")).toBeHidden();

  await addRow.click();
  await field(2, "서비스").selectOption({ label: "PostgreSQL" });
  await expect(field(2, "포트")).toHaveValue("5432");
  await field(2, "출발지").fill("10.0.0");
  await expect(page.getByText("올바른 IPv4 CIDR이 아닙니다")).toBeVisible();
  await expect(submit).toBeDisabled();
  await field(2, "출발지").fill("203.0.113.7");
  await field(2, "설명").fill("사무실");

  await addRow.click();
  await field(3, "포트").fill("9000-8000");
  await expect(page.getByText("1~65535 사이의 포트나 범위를 넣으세요")).toBeVisible();
  await field(3, "포트").fill("8000-8100");
  await field(3, "상대 종류").selectOption({ label: "보안 그룹" });

  // A row that repeats another holds everything back until it is taken out.
  await addRow.click();
  await field(4, "서비스").selectOption({ label: "HTTP" });
  await field(4, "상대 종류").selectOption({ label: "모든 주소" });
  await expect(page.getByText("같은 규칙이 있습니다")).toBeVisible();
  await expect(submit).toBeDisabled();
  await shot(page, "sg-rule-duplicate");
  await page.getByRole("button", { name: "4번째 규칙 빼기" }).click();
  await shot(page, "sg-rule");
  await expect(submit).toHaveText("규칙 3개 추가");
  // On a phone each control stays under its heading.
  await page.setViewportSize({ width: 390, height: 800 });
  const left = async (target: ReturnType<typeof page.getByText>) => (await target.boundingBox())?.x;
  expect(await left(page.getByText("포트", { exact: true }))).toBe(await left(field(1, "포트")));
  await page.setViewportSize({ width: 1440, height: 1000 });

  // The server refuses a group that was deleted meanwhile, naming the row, and nothing is added.
  const other = (await (await request.post(`${base}/security-groups`, { data: { name: `gone-${suffix}`, networkId } })).json()).data;
  await page.reload();
  await field(1, "서비스").selectOption({ label: "HTTP" });
  await field(1, "출발지").fill("203.0.113.7");
  await addRow.click();
  await field(2, "포트").fill("9000");
  await field(2, "상대 종류").selectOption({ label: "보안 그룹" });
  await field(2, "출발지").selectOption({ label: `gone-${suffix}` });
  expect((await request.delete(`${base}/security-groups/${other.id}`)).ok()).toBeTruthy();
  await submit.click();
  await expect(page.getByText(/^2번째 규칙: /)).toBeVisible();
  await expect(field(2, "출발지").locator("option:checked")).toHaveText("보안 그룹 선택");
  await expect(submit).toBeDisabled();
  await page.getByRole("button", { name: "2번째 규칙 빼기" }).click();

  // Fill the rows again.
  await field(1, "상대 종류").selectOption({ label: "모든 주소" });
  await addRow.click();
  await field(2, "서비스").selectOption({ label: "PostgreSQL" });
  await field(2, "출발지").fill("203.0.113.7");
  await field(2, "설명").fill("사무실");
  await addRow.click();
  await field(3, "포트").fill("8000-8100");
  await field(3, "상대 종류").selectOption({ label: "보안 그룹" });
  await submit.click();
  await expect(page.getByRole("tab", { name: "인바운드 (3)" })).toBeVisible();
  await expect(page.getByRole("row", { name: /PostgreSQL/ })).toContainText("203.0.113.7/32");
  await expect(page.getByRole("row", { name: /8000-8100/ })).toContainText(groupName);

  // A rule the group already has is caught too. Going back leaves the group as it was, on the same tab.
  await page.getByRole("tab", { name: "아웃바운드 (1)" }).click();
  await addRule.click();
  await expect(page.getByRole("heading", { name: "아웃바운드 규칙 추가" })).toBeVisible();
  await expect(field(1, "상대 종류")).toHaveValue("any");
  await field(1, "서비스").selectOption({ label: "전체" });
  await expect(page.getByText("같은 규칙이 있습니다")).toBeVisible();
  // An inbound rule does not take over "any address".
  await page.getByText("인바운드", { exact: true }).click();
  await expect(field(1, "상대 종류")).toHaveValue("cidr");
  await page.getByText("아웃바운드", { exact: true }).click();
  await page.getByRole("button", { name: "취소" }).click();
  await expect(page.getByRole("tab", { name: "아웃바운드 (1)" })).toHaveAttribute("aria-selected", "true");
  await page.getByRole("tab", { name: "인바운드 (3)" }).click();

  // Delete a rule.
  await page.getByRole("checkbox", { name: /8000-8100/ }).check();
  await shot(page, "sg-detail");
  await page.getByRole("button", { name: "삭제", exact: true }).click();
  await dialog.getByRole("button", { name: /삭제/ }).click();
  await expect(page.getByRole("tab", { name: "인바운드 (2)" })).toBeVisible();

  // Create a VM: the default group is picked, and at least one is needed.
  await page.goto(`/projects/${project}/vms/new`);
  await page.getByLabel("가상 머신 이름").fill(vmName);
  await page.getByRole("radiogroup", { name: /공용 이미지/ }).getByText("CirrOS").first().click();
  await page.getByLabel("VPC", { exact: true }).selectOption(networkId);
  await page.getByRole("radiogroup", { name: "서브넷" }).getByText("pub", { exact: true }).click();
  const picker = page.getByRole("group", { name: "보안 그룹" });
  await expect(picker.getByRole("checkbox", { name: /default/ })).toBeChecked();
  await picker.getByRole("checkbox", { name: /default/ }).uncheck();
  await expect(picker.getByText("하나 이상 고르세요")).toBeVisible();
  const create = page.getByRole("button", { name: "가상 머신 만들기" });
  await expect(create).toBeDisabled();
  await picker.getByRole("checkbox", { name: new RegExp(groupName) }).check();
  await picker.getByRole("checkbox", { name: /default/ }).check();
  await picker.scrollIntoViewIfNeeded();
  await shot(page, "vm-create");
  await create.click();
  await expect(page.getByRole("heading", { name: vmName })).toBeVisible();

  // Change its groups.
  await page.getByRole("tab", { name: "네트워크" }).click();
  await expect(page.getByRole("link", { name: "default", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "보안 그룹 변경" }).click();
  await dialog.getByRole("checkbox", { name: /default/ }).uncheck();
  await shot(page, "vm-groups");
  await dialog.getByRole("button", { name: "저장" }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("link", { name: "default", exact: true })).toBeHidden();
  await expect(page.getByRole("link", { name: groupName })).toBeVisible();

  // Attach a new floating IP once the VM has an address.
  const attach = page.getByRole("button", { name: "플로팅 IP 연결", exact: true });
  await expect(attach).toBeEnabled({ timeout: 5 * 60 * 1000 });
  await attach.click();
  await dialog.getByLabel("플로팅 IP").selectOption({ label: "새로 할당" });
  await shot(page, "fip-attach");
  await dialog.getByRole("button", { name: "연결", exact: true }).click();
  await expect(dialog).toBeHidden({ timeout: 60 * 1000 });
  await expect(page.getByRole("button", { name: "플로팅 IP 연결 끊기" })).toBeVisible();
  ownAddress = (await list<{ address: string; target: { name: string } | null }>(request, "floating-ips")).find((ip) => ip.target?.name === vmName)!.address;
  await expect(page.getByText(ownAddress)).toBeVisible();
  await expect(page.getByText("연결됨", { exact: true })).toBeVisible({ timeout: 4 * 60 * 1000 });
  await shot(page, "vm-network");

  // A group in use is skipped by a delete.
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "보안 그룹" }).click();
  await page.getByRole("checkbox", { name: `${vpcName} ${groupName} 선택` }).check();
  await shot(page, "sg-list");
  await page.getByRole("button", { name: "삭제", exact: true }).click();
  await expect(dialog.getByText(/가상 머신 1대에서 사용/)).toBeVisible();
  await shot(page, "sg-delete");
  await dialog.getByRole("button", { name: "취소" }).click();

  // An attached floating IP is skipped by a release; detach it, attach it again from the list, then let it go.
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "플로팅 IP" }).click();
  const row = page.getByRole("row", { name: new RegExp(ownAddress.replaceAll(".", "\\.")) });
  await expect(row).toContainText(vmName);
  await row.getByRole("checkbox").check();
  await shot(page, "fip-list");
  await page.getByRole("button", { name: "해제", exact: true }).click();
  await expect(dialog.getByText(new RegExp(`${vmName}에 연결됨`))).toBeVisible();
  await shot(page, "fip-release");
  await dialog.getByRole("button", { name: "취소" }).click();
  await row.getByRole("button", { name: "연결 끊기" }).click();
  await dialog.getByRole("button", { name: "연결 끊기" }).click();
  await expect(row).toContainText("연결 안 됨", { timeout: 2 * 60 * 1000 });
  await row.getByRole("button", { name: "연결", exact: true }).click();
  await expect(dialog.getByLabel("연결 대상", { exact: true })).toContainText(vmName);
  await shot(page, "fip-attach-list");
  await dialog.getByRole("button", { name: "취소" }).click();
  await page.getByRole("button", { name: "해제", exact: true }).click();
  await dialog.getByRole("button", { name: "1개 해제" }).click();
  await expect(row).toBeHidden();
});
