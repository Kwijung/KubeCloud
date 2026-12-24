import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

// Load balancers end to end: make one with two listeners and a new floating IP, change its listeners, and delete it.
// Its VPC is made through the API. It has no VMs: that traffic reaches targets is tested by backend/e2e.
const project = "platform";
const base = `/api/v1/projects/${project}`;
const suffix = String(Date.now() % 100000);
const vpcName = `e2e-lbvpc-${suffix}`;
const lbName = `e2e-lb-${suffix}`;
const net = `10.${112 + (Number(suffix) % 38)}`; // clear of the ranges the cluster uses itself
let networkId = "";

const shot = async (page: Page, name: string) => {
  if (process.env.SHOTS) {
    await page.screenshot({ path: `${process.env.SHOTS}/${name}.png`, fullPage: true });
  }
};

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("kloudia-language", "ko");
    window.localStorage.setItem("kloudia-admin-mode", "false");
  });
});

test.afterAll(async ({ request }) => {
  if (!networkId) {
    return;
  }
  // Clean up after a failure: what is attached, then the load balancers, the subnets and the VPC.
  const read = async (path: string) => (await (await request.get(`${base}/${path}`)).json()).data ?? [];
  for (const ip of (await read("floating-ips")).filter((ip: { target?: { networkId: string } }) => ip.target?.networkId === networkId)) {
    await request.delete(`${base}/floating-ips/${ip.id}/target`);
    await request.delete(`${base}/floating-ips/${ip.id}`);
  }
  for (const lb of await read(`load-balancers?networkId=${networkId}`)) {
    await request.delete(`${base}/load-balancers/${lb.id}`);
  }
  for (const subnet of await read(`networks/${networkId}/subnets`)) {
    await request.delete(`${base}/networks/${networkId}/subnets/${subnet.id}`);
  }
  await request.delete(`${base}/networks/${networkId}`);
});

test("make a load balancer, change its listeners and delete it", async ({ page, request }) => {
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(health.vpcNetworking === false, "the cluster has no VPC networking");

  const created = await request.post(`${base}/networks`, {
    data: {
      name: vpcName,
      cidr: `${net}.0.0/16`,
      subnets: [
        { name: "pub", cidr: `${net}.1.0/24`, type: "public" },
        { name: "priv", cidr: `${net}.2.0/24`, type: "private" },
      ],
    },
  });
  expect(created.ok()).toBeTruthy();
  const vpc = (await created.json()).data;
  networkId = vpc.id ?? vpc.network.id;

  await page.goto(`/projects/${project}`);
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "로드 밸런서" }).click();
  await expect(page.getByRole("heading", { name: "로드 밸런서", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "로드 밸런서 만들기" }).click();

  // Create: a floating IP needs a public subnet, and wrong input holds the button back.
  const submit = page.getByRole("button", { name: "만들기", exact: true });
  const field = (name: string) => page.getByLabel(name, { exact: true });
  await field("이름").fill(lbName);
  await field("VPC").selectOption(networkId);
  await field("서브넷").selectOption({ label: `priv · 프라이빗 (${net}.2.0/24)` });
  await expect(field("플로팅 IP")).toBeDisabled();
  await expect(page.getByText("퍼블릭 서브넷에서만 연결할 수 있습니다")).toBeVisible();
  await field("서브넷").selectOption({ label: `pub · 퍼블릭 (${net}.1.0/24)` });

  await field("리스너 1 포트").fill("70000");
  await expect(page.getByText("1~65535")).toBeVisible();
  await expect(submit).toBeDisabled();
  await field("리스너 1 포트").fill("80");
  await field("리스너 1 대상 포트").fill("8080");
  await expect(submit).toBeEnabled();
  await expect(page.getByRole("button", { name: "리스너 1 빼기" })).toBeDisabled();
  await field("리스너 1 허용 대역").fill("10.0.0");
  await expect(page.getByText("올바른 IPv4 대역이 아닙니다")).toBeVisible();
  await expect(submit).toBeDisabled();
  await field("리스너 1 허용 대역").fill("10.0.0.0/8, 203.0.113.7");

  // A new listener starts with the settings of the one before it.
  await page.getByRole("button", { name: "리스너 추가" }).click();
  await expect(field("리스너 2 허용 대역")).toHaveValue("10.0.0.0/8, 203.0.113.7");
  await field("리스너 2 포트").fill("80");
  await field("리스너 2 대상 포트").fill("8443");
  await expect(page.getByText("이미 쓰는 포트")).toHaveCount(2);
  await expect(submit).toBeDisabled();
  await field("리스너 2 포트").fill("443");
  await field("리스너 2 분산 방식").selectOption({ label: "소스 IP" });
  const floating = health.floatingIps !== false;
  if (floating) {
    await field("플로팅 IP").selectOption({ label: "새로 할당" });
  }
  await shot(page, "lb-create");
  await submit.click();

  // Its page.
  await expect(page.getByRole("heading", { name: lbName, exact: true })).toBeVisible();
  await expect(page.getByText("사용 가능")).toBeVisible({ timeout: 5 * 60 * 1000 });
  const row = (port: number) => page.getByRole("row", { name: new RegExp(`TCP ${port}(?!\\d)`) });
  await expect(row(80)).toContainText("10.0.0.0/8, 203.0.113.7/32");
  await expect(row(443)).toContainText("소스 IP");
  await expect(row(443)).toContainText("대상 없음");
  await shot(page, "lb-detail");

  // Add a listener, then change its port.
  await page.getByRole("button", { name: "리스너 추가" }).click();
  await field("리스너 포트").fill("443");
  await field("리스너 대상 포트").fill("9000");
  await expect(page.getByText("이미 쓰는 포트")).toBeVisible();
  await expect(page.getByRole("button", { name: "추가", exact: true })).toBeDisabled();
  await field("리스너 포트").fill("9000");
  await page.getByRole("button", { name: "추가", exact: true }).click();
  await expect(row(9000)).toContainText("0.0.0.0/0");
  await page.getByRole("button", { name: "리스너 9000 수정" }).click();
  await field("리스너 포트").fill("9001");
  await field("리스너 분산 방식").selectOption({ label: "최소 연결" });
  await page.getByRole("button", { name: "저장" }).click();
  await expect(row(9001)).toContainText("최소 연결");
  await expect(row(9000)).toHaveCount(0);

  // Delete two listeners; the last one has to stay.
  const remove = page.getByRole("button", { name: "삭제", exact: true });
  const dialog = page.getByRole("dialog");
  await page.getByRole("checkbox", { name: "리스너 443 선택" }).check();
  await page.getByRole("checkbox", { name: "리스너 9001 선택" }).check();
  await remove.click();
  await dialog.getByRole("button", { name: "2개 삭제" }).click();
  await expect(dialog).toBeHidden();
  await expect(row(443)).toHaveCount(0);
  await page.getByRole("checkbox", { name: "리스너 80 선택" }).check();
  await expect(remove).toBeDisabled();

  // The floating IP leads back here, and can be detached and attached again.
  if (floating) {
    const address = (await (await request.get(`${base}/load-balancers?networkId=${networkId}`)).json()).data[0].floatingIp.address;
    await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "플로팅 IP" }).click();
    await page.getByRole("row", { name: new RegExp(address.replaceAll(".", "\\.")) }).getByRole("link", { name: lbName }).click();
    await page.getByRole("button", { name: "연결 끊기" }).click();
    await dialog.getByRole("button", { name: "연결 끊기" }).click();
    await page.getByRole("button", { name: "연결", exact: true }).click();
    await dialog.getByLabel("플로팅 IP").selectOption({ label: address });
    await dialog.getByRole("button", { name: "연결", exact: true }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText(address, { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "연결 끊기" }).click();
    await dialog.getByRole("button", { name: "연결 끊기" }).click();
    await expect(page.getByText(address, { exact: true })).toBeHidden();
    const ip = (await (await request.get(`${base}/floating-ips`)).json()).data.find((item: { address: string }) => item.address === address);
    expect((await request.delete(`${base}/floating-ips/${ip.id}`)).ok()).toBeTruthy();
  }

  // Its subnet cannot go first; then delete it from the list.
  const subnetId = (await (await request.get(`${base}/load-balancers?networkId=${networkId}`)).json()).data[0].subnetId;
  expect((await request.delete(`${base}/networks/${networkId}/subnets/${subnetId}`)).status()).toBe(409);
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "로드 밸런서" }).click();
  await page.getByLabel("이름 또는 IP로 찾기").fill(lbName);
  await page.getByRole("checkbox", { name: `${vpcName} ${lbName} 선택` }).check();
  await shot(page, "lb-list");
  await remove.click();
  await expect(dialog.getByText("이 주소로 들어오는 연결이 모두 끊깁니다. 되돌릴 수 없습니다.")).toBeVisible();
  await dialog.getByRole("button", { name: "1개 삭제" }).click();
  await expect(page.getByRole("link", { name: lbName })).toHaveCount(0);
});
