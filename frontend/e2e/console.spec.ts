import { expect, test } from "@playwright/test";
import type { APIRequestContext, Page } from "@playwright/test";

// These tests drive the deployed console the way an operator does. They create their own resources with
// a unique suffix and remove them through the UI; API calls are used only to clean up after a failure.
const project = "platform";
const suffix = String(Date.now() % 100000);

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

// vpcNetworking says whether the cluster under test has VPC networking (kube-ovn) turned on.
async function vpcNetworking(request: APIRequestContext) {
  const health = await (await request.get("/api/v1/health")).json();
  return health.vpcNetworking !== false;
}

// publicSubnets says whether the cluster under test can give public subnets NAT (has the external network).
async function publicSubnets(request: APIRequestContext) {
  const health = await (await request.get("/api/v1/health")).json();
  return health.publicSubnets !== false;
}

async function confirmDialog(page: Page, button: string) {
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: button, exact: true }).click();
  await expect(dialog).toBeHidden();
}

test("navigation and admin mode", async ({ page }) => {
  await page.goto("/");
  await expect(page).toHaveURL(/\/projects\/[^/]+$/);
  await expect(page.getByRole("heading", { name: "대시보드" })).toBeVisible();
  await expect(page.getByText("API 정상")).toBeVisible();

  const nav = page.getByRole("navigation", { name: "주 메뉴" });
  await nav.getByRole("link", { name: "가상 머신" }).click();
  await expect(page.getByRole("heading", { name: "가상 머신", exact: true })).toBeVisible();
  await nav.getByRole("link", { name: "이미지" }).click();
  await expect(page.getByRole("heading", { name: "이미지", exact: true })).toBeVisible();
  await page.getByRole("tab", { name: /공용 이미지/ }).click();
  await expect(page.getByRole("button", { name: "이미지 등록" })).toBeDisabled();
  await nav.getByRole("link", { name: "VPC" }).click();
  await expect(page.getByRole("heading", { name: "VPC", exact: true })).toBeVisible();
  await nav.getByRole("link", { name: "서브넷" }).click();
  await expect(page.getByRole("heading", { name: "서브넷", exact: true })).toBeVisible();
  // Features not built yet are listed as planned, not as links.
  await expect(nav.getByText("로드 밸런서")).toBeVisible();
  await expect(nav.getByRole("link", { name: "로드 밸런서" })).toHaveCount(0);

  // Admin pages appear only in admin mode.
  await expect(nav.getByRole("link", { name: "클러스터" })).toHaveCount(0);
  await page.getByRole("switch", { name: "관리자 모드" }).check({ force: true });
  await nav.getByRole("link", { name: "클러스터" }).click();
  await expect(page.getByRole("heading", { name: "구성 요소 점검" })).toBeVisible();
  await expect(page.getByRole("cell", { name: "kube-ovn-vpc" })).toBeVisible();
  await nav.getByRole("link", { name: "머신 타입" }).click();
  await expect(page.getByRole("button", { name: "머신 타입 추가" })).toBeVisible();
  await nav.getByRole("link", { name: "공용 이미지" }).click();
  await page.getByRole("button", { name: "공용 이미지 등록" }).click();
  await expect(page.getByRole("dialog", { name: "공용 이미지 등록" })).toBeVisible();
  await page.getByRole("dialog").getByRole("button", { name: "취소" }).click();
  // Leaving admin mode on an admin page goes back to the project.
  await page.getByRole("switch", { name: "관리자 모드" }).uncheck({ force: true });
  await expect(page).toHaveURL(/\/projects\//);

  // The language switch translates the console.
  await page.getByRole("combobox", { name: "언어" }).selectOption("en");
  await expect(page.getByRole("heading", { name: "Dashboard" })).toBeVisible();
});

test("machine type management", async ({ page, request }) => {
  const name = `ui-${suffix}`;
  test.info().annotations.push({ type: "machine-type", description: name });
  await page.goto("/admin/machine-types");
  await page.getByRole("button", { name: "머신 타입 추가" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("이름").fill(name);
  await dialog.getByLabel("vCPU").fill("1");
  await dialog.getByLabel("메모리 (GiB)").fill("0.5");
  await dialog.getByLabel("루트 디스크 (GiB)").fill("3");
  await dialog.getByRole("button", { name: "저장" }).click();
  await expect(dialog).toBeHidden();
  try {
    const row = page.getByRole("row", { name: new RegExp(name) });
    await expect(row).toContainText("512 MiB");
    await expect(row).toContainText("3 GiB");

    // A duplicate name is refused with an explanation.
    await page.getByRole("button", { name: "머신 타입 추가" }).click();
    await dialog.getByLabel("이름").fill(name);
    await dialog.getByRole("button", { name: "저장" }).click();
    await expect(dialog.getByText("같은 이름의 머신 타입이 이미 있습니다")).toBeVisible();
    await dialog.getByRole("button", { name: "취소" }).click();

    // Rename, then hide it from projects.
    await row.getByRole("button", { name: `${name} 편집` }).click();
    await dialog.getByLabel("이름").fill(`${name}-x`);
    await dialog.getByRole("button", { name: "저장" }).click();
    await expect(dialog).toBeHidden();
    const renamed = page.getByRole("row", { name: new RegExp(`${name}-x`) });
    await renamed.getByRole("switch").uncheck({ force: true });
    await expect(renamed.getByText("숨김")).toBeVisible();
    // Hidden machine types are no longer offered to projects.
    await expect
      .poll(async () => ((await (await request.get("/api/v1/machine-types")).json()).data as Array<{ name: string }>).map((f) => f.name))
      .not.toContain(`${name}-x`);

    await renamed.getByRole("checkbox").first().check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "1개 삭제");
    await expect(renamed).toHaveCount(0);
  } finally {
    await deleteMachineTypesNamed(request, name);
  }
});

test("custom VM size", async ({ page, request }) => {
  const original = (await (await request.get("/api/v1/machine-types/custom")).json()).data;
  try {
    // Off: the create page only offers the list.
    await request.put("/api/v1/admin/machine-types/custom", { data: { ...original, enabled: false } });
    await page.goto(`/projects/${project}/vms/new`);
    await expect(page.getByRole("radiogroup", { name: "머신 타입" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "직접 입력" })).toHaveCount(0);

    // An admin allows it with limits.
    await page.goto("/admin/machine-types");
    const form = page.getByRole("form", { name: "직접 입력" });
    await form.getByLabel("vCPU 최대").fill("4");
    await form.getByLabel("메모리 최대 (GiB)").fill("8");
    await form.getByLabel("루트 디스크 최대 (GiB)").fill("50");
    await page.getByRole("switch", { name: "허용" }).check({ force: true });
    await expect(form.getByText("프로젝트 한도 기능이 생기기 전까지")).toBeVisible();
    await form.getByRole("button", { name: "저장" }).click();
    await expect(form.getByRole("button", { name: "저장" })).toBeDisabled();
    await expect
      .poll(async () => (await (await request.get("/api/v1/machine-types/custom")).json()).data)
      .toEqual({ enabled: true, maxCpu: 4, maxMemoryBytes: 8 * 1024 ** 3, maxRootDiskBytes: 50 * 1024 ** 3 });

    // The create page now lets users enter a size within the limits.
    await page.goto(`/projects/${project}/vms/new`);
    await page.getByLabel("가상 머신 이름").fill(`custom-${suffix}`);
    await page.getByRole("tab", { name: "직접 입력" }).click();
    await page.getByLabel("vCPU").fill("6");
    await expect(page.getByText("허용 범위를 벗어났습니다")).toBeVisible();
    await expect(page.getByRole("button", { name: "가상 머신 만들기" })).toBeDisabled();
    await page.getByLabel("vCPU").fill("2");
    await page.getByLabel("메모리 (GiB)").fill("1.5");
    await expect(page.getByText("허용 범위를 벗어났습니다")).toHaveCount(0);
    await expect(page.locator(".create-summary")).toContainText("직접 입력 · 2 vCPU · 1.5 GiB");
  } finally {
    await request.put("/api/v1/admin/machine-types/custom", { data: original });
  }
});

test("VPC networking off", async ({ page, request }) => {
  test.skip(await vpcNetworking(request), "the cluster has VPC networking");
  // The network pages say why nothing can be made, and the API agrees.
  await page.goto(`/projects/${project}/vpcs`);
  await expect(page.getByText("이 클러스터는 VPC 네트워크가 꺼져 있습니다").first()).toBeVisible();
  await expect(page.getByRole("button", { name: "VPC 만들기" })).toBeDisabled();
  await page.goto(`/projects/${project}/subnets`);
  await expect(page.getByRole("button", { name: "서브넷 추가" })).toBeDisabled();
  const refused = await request.post(`/api/v1/projects/${project}/networks`, { data: { name: `off${suffix}`, cidr: "172.30.0.0/16" } });
  expect(refused.status()).toBe(409);
  // VPCs left from before are shown as unavailable, not as ready.
  for (const projectId of ["platform", "data"]) {
    const listed = (await (await request.get(`/api/v1/projects/${projectId}/networks`)).json()).data ?? [];
    for (const network of listed) {
      expect(network.status).toBe("Unavailable");
    }
  }
  // VM creation offers the default pod network only.
  await page.goto(`/projects/${project}/vms/new`);
  await expect(page.getByText("이 클러스터는 VPC 네트워크가 꺼져 있어 기본 파드 네트워크에 붙습니다.")).toBeVisible();
  await expect(page.getByLabel("VPC", { exact: true })).toHaveCount(0);
});

test("VPC and subnet lifecycle", async ({ page, request }) => {
  test.skip(!(await vpcNetworking(request)), "the cluster has no VPC networking");
  const name = `ui${suffix}`;
  // 172.20-29/16: private, and clear of the cluster ranges in KLOUDIA_RESERVED_CIDRS and the API e2e VPCs (10.60-89).
  const octet = 20 + (Number(suffix) % 10);
  // The first VPC list is read before the VPC exists but arrives after it is created: the new VPC must still show.
  const created = page.waitForResponse((response) => response.request().method() === "POST" && response.url().endsWith("/networks"), { timeout: 0 });
  created.catch(() => {});
  let held = false;
  await page.route(`**/projects/${project}/networks`, async (route) => {
    if (held || route.request().method() !== "GET") {
      return route.continue();
    }
    held = true;
    const response = await route.fetch();
    await created;
    await new Promise((resolve) => setTimeout(resolve, 1000));
    await route.fulfill({ response });
  });
  await page.goto(`/projects/${project}/vpcs`);
  await page.getByRole("button", { name: "VPC 만들기" }).click();
  await expect(page).toHaveURL(new RegExp(`/projects/${project}/vpcs/new$`));
  await page.getByLabel("이름", { exact: true }).fill(name);
  await page.getByLabel("CIDR", { exact: true }).fill(`172.${octet}.0.0/16`);
  // The page starts with a public (private where public subnets cannot get out) and a private subnet; keep the first.
  const pub = await publicSubnets(request);
  if (!pub) {
    await expect(page.getByRole("radio", { name: "퍼블릭" }).first()).toBeDisabled();
  }
  await page.getByLabel("1번째 서브넷 이름").fill("pub");
  await page.getByRole("button", { name: "2번째 서브넷 빼기" }).click();
  // A subnet outside the VPC range is caught before anything is sent.
  await page.getByLabel("1번째 서브넷 CIDR").fill("10.250.1.0/24");
  await expect(page.getByText("VPC 대역 밖입니다")).toBeVisible();
  const submit = page.locator(".create-summary").getByRole("button", { name: "VPC 만들기" });
  await expect(submit).toBeDisabled();
  await page.getByLabel("1번째 서브넷 CIDR").fill(`172.${octet}.1.0/24`);
  await expect(page.locator(".create-summary")).toContainText(pub ? "1개 (퍼블릭 1 · 프라이빗 0)" : "1개 (퍼블릭 0 · 프라이빗 1)");
  await submit.click();
  try {
    await expect(page.getByRole("heading", { name })).toBeVisible({ timeout: 60000 });
    await expect(page.getByText(`172.${octet}.0.0/16 · 다른 VPC와 격리된 가상 라우터`)).toBeVisible();
    const row = page.getByRole("row", { name: /pub/ });
    await expect(row).toContainText(`172.${octet}.1.1`);
    await expect(row).toContainText(pub ? "아웃바운드 허용 (NAT)" : "차단");
    // The cluster sets the subnet up; the page refreshes until it is available.
    await expect(row).toContainText("사용 가능", { timeout: 60000 });

    // Adding a subnet starts at the next free /24, and the API still refuses one outside the VPC.
    await page.getByRole("button", { name: "서브넷 추가" }).click();
    let dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("CIDR")).toHaveValue(`172.${octet}.2.0/24`);
    await dialog.getByLabel("이름").fill("priv");
    await dialog.getByLabel("CIDR").fill("10.250.1.0/24");
    await dialog.getByRole("button", { name: "서브넷 추가" }).click();
    await expect(dialog.getByText("서브넷 CIDR이 VPC CIDR 밖에 있습니다")).toBeVisible();
    // A subnet added here shows in the VPC's subnet table.
    await dialog.getByLabel("이름").fill("cache");
    await dialog.getByLabel("CIDR").fill(`172.${octet}.3.0/24`);
    await dialog.getByRole("button", { name: "서브넷 추가" }).click();
    await expect(dialog).toBeHidden({ timeout: 60000 });
    const cacheRow = page.getByRole("row", { name: /cache/ });
    await expect(cacheRow).toContainText(`172.${octet}.3.0/24`);
    await cacheRow.getByRole("checkbox", { name: "cache 선택" }).check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "1개 삭제");
    await expect(cacheRow).toHaveCount(0, { timeout: 60000 });

    // The subnet list shows subnets of every VPC, and adds one to the VPC it is filtered to.
    await page.goto(`/projects/${project}/subnets`);
    const listed = page.getByRole("row", { name: new RegExp(`pub.*${name}`) });
    await expect(listed).toContainText(`172.${octet}.1.0/24`);
    await expect(listed).toContainText(pub ? "퍼블릭" : "프라이빗");
    await page.getByLabel("VPC 필터").selectOption({ label: name });
    await page.getByRole("button", { name: "서브넷 추가" }).click();
    dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("VPC", { exact: true })).toHaveValue(`${project}-${name}`);
    await expect(dialog.getByLabel("CIDR")).toHaveValue(`172.${octet}.2.0/24`);
    await dialog.getByLabel("이름").fill("priv");
    await dialog.getByRole("button", { name: "서브넷 추가" }).click();
    await expect(dialog).toBeHidden({ timeout: 60000 });
    // The list deletes subnets too, without going to the VPC.
    const privListed = page.getByRole("row", { name: new RegExp(`priv.*${name}`) });
    await expect(privListed).toContainText("프라이빗");
    await privListed.getByRole("checkbox", { name: "priv 선택" }).check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "1개 삭제");
    await expect(privListed).toHaveCount(0, { timeout: 60000 });

    // The VPC list skips a VPC that still has subnets, before sending anything.
    await page.goto(`/projects/${project}/vpcs`);
    await page.getByRole("checkbox", { name: `${name} 선택` }).check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    dialog = page.getByRole("dialog");
    await expect(dialog.getByText("서브넷 1개 남음 · 건너뜀")).toBeVisible();
    await expect(dialog.getByRole("button", { name: "삭제할 항목 없음" })).toBeDisabled();
    await dialog.getByRole("button", { name: "취소" }).click();
    await page.getByRole("link", { name, exact: true }).click();
    await expect(page.getByRole("heading", { name })).toBeVisible();

    // A VPC with subnets cannot be deleted.
    await page.getByRole("button", { name: "VPC 삭제" }).click();
    await confirmDialog(page, "삭제");
    await expect(page.getByText("서브넷이 남아 있는 VPC는 삭제할 수 없습니다")).toBeVisible();

    await row.getByRole("checkbox", { name: "pub 선택" }).check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "1개 삭제");
    await expect(page.getByText("서브넷이 없습니다")).toBeVisible({ timeout: 60000 });
    // The VPC list deletes the checked VPCs.
    await page.goto(`/projects/${project}/vpcs`);
    await page.getByRole("checkbox", { name: `${name} 선택` }).check();
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "1개 삭제");
    await expect(page.getByRole("link", { name, exact: true })).toHaveCount(0, { timeout: 60000 });
  } finally {
    await deleteVPC(request, `${project}-${name}`);
  }
});

test("VM lifecycle with console and boot log", async ({ page, browser, request }) => {
  test.setTimeout(20 * 60 * 1000);
  const name = `ui-${suffix}`;
  const vmId = `${project}-${name}`;
  await page.goto(`/projects/${project}/vms/new`);
  await page.getByLabel("가상 머신 이름").fill(name);
  await page.getByRole("radiogroup", { name: /공용 이미지/ }).getByText("CirrOS", { exact: false }).first().click();
  await page.getByRole("radiogroup", { name: "머신 타입" }).getByRole("radio", { name: "Small" }).check();
  await page.getByLabel("사용자 이름").fill("cirros");
  await page.getByLabel("비밀번호").fill("gocubsgo");
  await page.getByRole("button", { name: "가상 머신 만들기" }).click();
  try {
    await expect(page).toHaveURL(new RegExp(`/vms/${vmId}$`));
    await expect(page.getByRole("heading", { name })).toBeVisible();
    await expect(page.locator(".page-title-row").getByText("실행 중")).toBeVisible({ timeout: 6 * 60 * 1000 });

    // The VM appears in the list.
    await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "가상 머신" }).click();
    await page.getByLabel("이름, ID, 이미지로 검색").fill(name);
    await expect(page.getByRole("row", { name: new RegExp(name) })).toContainText("실행 중");
    // The actions menu offers only what applies to the picked VMs.
    await page.getByRole("checkbox", { name: `${name} 선택` }).check();
    await page.getByRole("button", { name: "작업" }).click();
    await expect(page.getByRole("menuitem", { name: "시작", exact: true })).toBeDisabled();
    await expect(page.getByRole("menuitem", { name: /중지/ })).toBeEnabled();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await page.getByRole("link", { name, exact: true }).click();

    // The boot log fills in without logging in.
    await page.getByRole("tab", { name: "콘솔" }).click();
    const bootLog = page.getByTestId("boot-log");
    await expect(async () => {
      await page.getByRole("button", { name: "새로 고침" }).click();
      await expect(bootLog).toContainText("login as 'cirros'", { timeout: 5000 });
    }).toPass({ timeout: 4 * 60 * 1000 });

    // Log in on the serial console and run a command.
    const terminal = page.getByTestId("terminal");
    await expect(page.getByText("연결됨")).toBeVisible();
    await login(page);
    await terminal.click();
    await page.keyboard.type("echo ui-$((6*7))");
    await page.keyboard.press("Enter");
    await expect(terminal).toContainText("ui-42");
    // Ctrl+C reaches the guest: it interrupts a long sleep.
    await page.keyboard.type("sleep 300; echo not-interrupted");
    await page.keyboard.press("Enter");
    // Wait for the echo of the command line so the shell is running sleep when Ctrl+C arrives.
    await expect(terminal).toContainText("echo not-interrupted");
    await page.waitForTimeout(2000);
    await page.keyboard.press("Control+c");
    await page.keyboard.type("echo after-$((1+1))");
    await page.keyboard.press("Enter");
    await expect(terminal).toContainText("after-2", { timeout: 30000 });

    // A second session sees the console is busy, and taking it over drops the first one.
    const otherContext = await browser.newContext({ baseURL: new URL(page.url()).origin, locale: "ko-KR" });
    await otherContext.addInitScript(() => window.localStorage.setItem("kloudia-language", "ko"));
    const other = await otherContext.newPage();
    await other.goto(`/projects/${project}/vms/${vmId}/console`);
    await expect(other.getByText("콘솔이 다른 곳에서 열려 있습니다")).toBeVisible();
    await other.getByRole("button", { name: "기존 세션 끊고 연결" }).click();
    await expect(other.locator(".card-title").getByText("연결됨")).toBeVisible();
    await expect(page.getByText("다른 세션이 콘솔을 가져갔습니다")).toBeVisible();
    await otherContext.close();
    // Reconnecting is the replaced session's own choice.
    await page.getByRole("button", { name: "다시 연결" }).click();
    await expect(page.locator(".card-title").getByText("연결됨")).toBeVisible();

    // Restart from the header, then delete through the confirmation dialog.
    await page.getByRole("button", { name: "다시 시작", exact: true }).click();
    await confirmDialog(page, "다시 시작");
    // The restart replaces the VM instance, which ends the console session.
    await expect(page.locator(".card-title").getByText("연결 끊김")).toBeVisible({ timeout: 2 * 60 * 1000 });
    await expect(page.locator(".page-title-row").getByText("실행 중")).toBeVisible({ timeout: 6 * 60 * 1000 });
    await page.getByRole("button", { name: "삭제", exact: true }).click();
    await confirmDialog(page, "삭제");
    await expect(page).toHaveURL(new RegExp(`/projects/${project}/vms$`));
  } finally {
    await request.delete(`/api/v1/projects/${project}/vms/${vmId}`);
  }
});

// login waits for the CirrOS login prompt in the terminal and signs in.
async function login(page: Page) {
  const terminal = page.getByTestId("terminal");
  await terminal.click();
  await expect(async () => {
    await page.keyboard.press("Enter");
    await expect(terminal).toContainText(/login:|\$ $/m, { timeout: 5000 });
  }).toPass({ timeout: 3 * 60 * 1000 });
  if ((await terminal.textContent())?.trimEnd().endsWith("$")) {
    return;
  }
  await page.keyboard.type("cirros");
  await page.keyboard.press("Enter");
  await expect(terminal).toContainText("Password:");
  await page.keyboard.type("gocubsgo");
  await page.keyboard.press("Enter");
  await expect(terminal).toContainText("$");
}

async function deleteMachineTypesNamed(request: APIRequestContext, prefix: string) {
  const response = await request.get("/api/v1/admin/machine-types");
  const machineTypes = ((await response.json()).data ?? []) as Array<{ id: string; name: string }>;
  for (const machineType of machineTypes.filter((f) => f.name.startsWith(prefix))) {
    await request.delete(`/api/v1/admin/machine-types/${machineType.id}`);
  }
}

async function deleteVPC(request: APIRequestContext, networkId: string) {
  const base = `/api/v1/projects/${project}/networks/${networkId}`;
  const subnets = await request.get(`${base}/subnets`);
  if (subnets.ok()) {
    for (const subnet of ((await subnets.json()).data ?? []) as Array<{ id: string }>) {
      await request.delete(`${base}/subnets/${subnet.id}`);
    }
  }
  // A deleted VM of the VPC may still be shutting down.
  await expect.poll(async () => [204, 404].includes((await request.delete(base)).status()), { timeout: 3 * 60 * 1000, intervals: [3000] }).toBeTruthy();
}
