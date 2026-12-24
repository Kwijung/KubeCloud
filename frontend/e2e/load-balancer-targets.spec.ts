import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

// What the load balancer pages send to the API, with the API answered here: that saving one listener keeps the
// targets of all, and what happens when things change under an open page.
type Listener = { port: number; targetPort: number; algorithm: string; allowedCidrs: string[]; vmIds: string[]; containerIds: string[] };

const createdAt = "2026-12-24T00:00:00Z";
const listener = (port: number, vmIds: string[], containerIds: string[] = []): Listener => ({
  port,
  targetPort: port + 8000,
  algorithm: "round_robin",
  allowedCidrs: ["0.0.0.0/0"],
  vmIds,
  containerIds,
});
const vm = (id: string) => ({ id, projectId: "p", name: id, imageId: "i", subnetId: "s1", status: "Running", createdAt, cpu: 1, memoryBytes: 1, rootDiskBytes: 1 });

// serve answers the API from state, which a test may change while a page is open.
async function serve(page: Page) {
  const state = {
    listeners: [listener(80, ["vm-a", "vm-b"]), listener(443, ["vm-a", "vm-b"])],
    vms: ["vm-a", "vm-b"],
    containers: [] as string[],
    networks: ["net-1"],
    ips: [{ id: "ip-1", address: "203.0.113.9" }],
    attached: "",
    ipStatus: "Ready",
    attachFails: false,
    gone: false,
    slowReads: 0, // how long a read of the load balancer takes
    puts: [] as Listener[][],
    creates: [] as { listeners: Listener[] }[],
  };
  const loadBalancer = () => ({
    id: "lb-1", projectId: "p", networkId: "net-1", networkName: "net-1", subnetId: "s1", subnetName: "s1", name: "web",
    privateIp: "10.0.1.250", status: "Ready", createdAt,
    floatingIp: state.attached ? { id: state.attached, address: "203.0.113.9" } : null,
    listeners: state.listeners.map(({ vmIds, containerIds, ...rest }) => ({
      ...rest,
      targets: [
        ...vmIds.map((id) => ({ vmId: id, vmName: id, containerId: "", containerName: "" })),
        ...containerIds.map((id) => ({ vmId: "", vmName: "", containerId: id, containerName: id })),
      ].map((target) => ({ ...target, privateIp: "", status: "unknown", blockedBySecurityGroup: target.containerId === "ctr-blocked" })),
    })),
  });
  await page.addInitScript(() => window.localStorage.setItem("kloudia-language", "ko"));
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1", "").replace("/projects/p/", "");
    const method = request.method();
    const reply = (data: unknown, status = 200) => route.fulfill({ status, json: { data } });
    const refuse = (status: number, code: string) => route.fulfill({ status, json: { error: { code, message: code } } });
    if (path === "/health") {
      return route.fulfill({ json: { status: "ok", vpcNetworking: true, publicSubnets: true, floatingIps: true, containers: true } });
    }
    if (path === "/projects") {
      return reply([{ id: "p", name: "p" }]);
    }
    if (path === "vms") {
      return reply(state.vms.map(vm));
    }
    if (path === "containers") {
      return reply(state.containers.map((id) => ({ id, name: id, networkId: "net-1", subnetId: "s1", privateIp: "10.0.1.9", status: "Running" })));
    }
    if (path === "networks") {
      return reply(state.networks.map((id) => ({ id, projectId: "p", name: id, cidr: "10.0.0.0/16", status: "Ready", createdAt })));
    }
    if (path.endsWith("/subnets")) {
      const networkId = path.split("/")[1];
      const id = networkId === "net-1" ? "s1" : `s-${networkId}`;
      return reply([{ id, networkId, projectId: "p", name: id, cidr: "10.0.1.0/24", gateway: "", type: "public", status: "Ready", createdAt }]);
    }
    if (path === "floating-ips") {
      const target = { type: "load_balancer", id: "lb-1", name: "web", networkId: "net-1", networkName: "net-1", privateIp: "10.0.1.250" };
      return reply(state.ips.map((ip) => ({ ...ip, projectId: "p", createdAt, status: state.attached === ip.id ? state.ipStatus : "Available", target: state.attached === ip.id ? target : null })));
    }
    if (path.endsWith("/target")) {
      if (method === "PUT" && state.attachFails) {
        return refuse(502, "FLOATING_IP_PROVISION_FAILED");
      }
      state.attached = method === "PUT" ? path.split("/")[1] : "";
      return reply({});
    }
    if (path === "load-balancers" && method === "POST") {
      state.creates.push(request.postDataJSON());
      state.listeners = request.postDataJSON().listeners;
      return reply(loadBalancer(), 201);
    }
    if (path === "load-balancers/lb-1/listeners") {
      state.puts.push(request.postDataJSON().listeners);
      state.listeners = request.postDataJSON().listeners;
      return reply(loadBalancer());
    }
    if (path === "load-balancers/lb-1") {
      const answer = loadBalancer();
      const { gone } = state;
      await new Promise((resolve) => setTimeout(resolve, state.slowReads));
      return gone ? refuse(404, "LOAD_BALANCER_NOT_FOUND") : reply(answer);
    }
    return reply([]);
  });
  return state;
}

const field = (page: Page, name: string) => page.getByLabel(name, { exact: true });
const save = (page: Page) => page.getByRole("button", { name: "저장" });

test("editing one listener keeps the targets of both, and a second edit starts from the first", async ({ page }) => {
  const state = await serve(page);
  await page.goto("/projects/p/load-balancers/lb-1/listeners/80");
  await field(page, "리스너 대상 포트").fill("9090");
  await save(page).click();
  // The page after saving must not show the listener as it was, even while it is being read again.
  state.slowReads = 3000;
  await page.getByRole("button", { name: "리스너 80 수정" }).click();
  await expect(field(page, "리스너 대상 포트")).toHaveValue("9090");
  state.slowReads = 0;
  await field(page, "리스너 분산 방식").selectOption({ label: "소스 IP" });
  await save(page).click();
  await expect(page.getByRole("row", { name: /TCP 80/ })).toContainText("소스 IP");
  expect(state.puts).toEqual([
    [{ ...listener(80, ["vm-a", "vm-b"]), targetPort: 9090 }, listener(443, ["vm-a", "vm-b"])],
    [{ ...listener(80, ["vm-a", "vm-b"]), targetPort: 9090, algorithm: "source_ip" }, listener(443, ["vm-a", "vm-b"])],
  ]);
});

test("a target missing from the VM list is shown and kept", async ({ page }) => {
  const state = await serve(page);
  state.vms = ["vm-a"];
  await page.goto("/projects/p/load-balancers/lb-1/listeners/80");
  await expect(page.getByRole("row", { name: /vm-b/ })).toContainText("목록에 없음");
  await field(page, "리스너 대상 포트").fill("9090");
  await save(page).click();
  await expect(page.getByRole("heading", { name: "web", exact: true })).toBeVisible();
  expect(state.puts[0][0].vmIds).toEqual(["vm-a", "vm-b"]);
});

test("saving a listener that changed or went away meanwhile is refused", async ({ page }) => {
  const state = await serve(page);
  await page.goto("/projects/p/load-balancers/lb-1/listeners/80");
  await field(page, "리스너 대상 포트").fill("9090");
  state.listeners = [listener(80, ["vm-a"]), listener(443, [])];
  await save(page).click();
  await expect(page.getByText("페이지를 연 뒤 이 리스너가 바뀌었습니다")).toBeVisible();
  state.listeners = [listener(443, [])];
  await save(page).click();
  await expect(page.getByText("페이지를 연 뒤 이 리스너가 삭제되었습니다")).toBeVisible();
  expect(state.puts).toEqual([]);
});

test("a load balancer deleted under its page is said to be gone", async ({ page }) => {
  const state = await serve(page);
  await page.goto("/projects/p/load-balancers/lb-1");
  await expect(page.getByText("사용 가능")).toBeVisible();
  state.gone = true;
  await expect(page.getByText("로드 밸런서를 찾을 수 없습니다")).toBeVisible();
});

test("the create page keeps its picks when a VPC appears, and tells of a floating IP that was not attached", async ({ page }) => {
  const state = await serve(page);
  await page.goto("/projects/p/load-balancers/new");
  await field(page, "이름").fill("web");
  await field(page, "리스너 1 포트").fill("80");
  await field(page, "리스너 1 대상 포트").fill("8080");
  await page.getByRole("checkbox", { name: "리스너 1 vm-b" }).check();
  await field(page, "플로팅 IP").selectOption({ label: "203.0.113.9" });

  // Another VPC takes the first place in the list, and the picked address goes elsewhere.
  const refresh = () =>
    page.evaluate(() => {
      window.dispatchEvent(new Event("visibilitychange"));
    });
  state.networks = ["net-2", "net-1"];
  state.attached = "ip-1";
  await refresh();
  await expect(field(page, "VPC").getByRole("option", { name: /net-2/ })).toBeAttached();
  await expect(field(page, "VPC")).toHaveValue("net-1");
  await expect(page.getByRole("checkbox", { name: "리스너 1 vm-b" })).toBeChecked();
  const submit = page.getByRole("button", { name: "만들기", exact: true });
  await expect(submit).toBeDisabled();

  state.attached = "";
  await refresh();
  await expect(submit).toBeEnabled();
  state.attachFails = true;
  await submit.click();
  const warning = page.getByText("로드 밸런서는 만들었지만 플로팅 IP가 연결되지 않았습니다");
  await expect(warning).toBeVisible();
  expect(state.creates[0].listeners[0].vmIds).toEqual(["vm-b"]);

  // Once one is attached the warning is over, also after a detach.
  state.attachFails = false;
  await page.getByRole("button", { name: "연결", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "연결", exact: true }).click();
  await expect(warning).toBeHidden();
  await page.getByRole("button", { name: "연결 끊기" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "연결 끊기" }).click();
  await expect(page.getByRole("button", { name: "연결", exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByRole("button", { name: "연결", exact: true })).toBeVisible();
  await expect(warning).toBeHidden();
});

test("containers are targets next to VMs, and one that is refused leads to its own page", async ({ page }) => {
  const state = await serve(page);
  state.containers = ["ctr-a", "ctr-blocked"];
  state.listeners = [listener(80, ["vm-a"], ["ctr-blocked"])];
  await page.goto("/projects/p/load-balancers/lb-1");
  await expect(page.getByRole("link", { name: "ctr-blocked 보안 그룹" })).toHaveAttribute("href", "/projects/p/containers/ctr-blocked");
  await expect(page.getByRole("link", { name: "ctr-blocked", exact: true })).toHaveAttribute("href", "/projects/p/containers/ctr-blocked");
  await page.getByRole("button", { name: "리스너 80 수정" }).click();
  await expect(page.getByRole("checkbox", { name: "리스너 ctr-blocked" })).toBeChecked();
  await page.getByRole("checkbox", { name: "리스너 ctr-a" }).check();
  await page.getByRole("checkbox", { name: "리스너 vm-a" }).uncheck();
  await save(page).click();
  await expect(page.getByRole("heading", { name: "web", exact: true })).toBeVisible();
  expect(state.puts[0][0].vmIds).toEqual([]);
  expect([...state.puts[0][0].containerIds].sort()).toEqual(["ctr-a", "ctr-blocked"]);
});

test("a floating IP that is not in place yet is said to be", async ({ page }) => {
  const state = await serve(page);
  state.attached = "ip-1";
  state.ipStatus = "Provisioning";
  await page.goto("/projects/p/load-balancers/lb-1");
  await expect(page.getByText("연결 중")).toBeVisible();
  state.ipStatus = "Ready";
  await expect(page.getByText("연결 중")).toBeHidden();
});
