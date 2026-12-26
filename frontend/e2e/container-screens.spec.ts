import { expect, test } from "@playwright/test";
import type { Page, WebSocketRoute } from "@playwright/test";

// The container screens with the API answered here: what they send, and how they show each state. That containers
// really run is tested by backend/e2e.
const createdAt = "2026-12-24T05:20:00Z";
const GB = 1024 ** 3;

type Fields = Record<string, unknown> & { id: string; name: string; status: string };

const container = (name: string, fields: Partial<Fields> = {}): Fields => ({
  id: `id-${name}`, projectId: "p", networkId: "net-1", networkName: "app", subnetId: "pub", subnetName: "web", subnetType: "public",
  name, image: "nginx:1.27", cpuMillis: 500, memoryBytes: GB, diskBytes: 10 * GB, privateIp: "10.20.1.31", restartPolicy: "always",
  command: [], env: [], securityGroups: [{ id: "sg-1", name: "default" }], floatingIp: null, createdAt,
  status: "Running", reason: "", message: "", exitCode: null, restartCount: 0, startedAt: createdAt, finishedAt: null,
  ...fields,
});

const shot = async (page: Page, name: string) => {
  if (process.env.SHOTS) {
    await page.screenshot({ path: `${process.env.SHOTS}/${name}.png`, fullPage: true });
  }
};

async function serve(page: Page, containers: Fields[], health: Record<string, boolean> = {}) {
  const state = { containers, calls: [] as { call: string; body?: unknown }[], attachFails: false, logFails: false, log: "started\nGET / 200\n" };
  await page.addInitScript(() => window.localStorage.setItem("fjord-language", "ko"));
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1", "").replace("/projects/p/", "");
    const method = request.method();
    const reply = (data: unknown, status = 200) => route.fulfill({ status, json: { data } });
    if (method !== "GET") {
      state.calls.push({ call: `${method} ${path}`, body: request.postDataJSON() ?? undefined });
    }
    if (path === "/health") {
      return route.fulfill({ json: { status: "ok", vpcNetworking: true, publicSubnets: true, floatingIps: true, containers: true, ...health } });
    }
    if (path === "/auth/me") {
      return reply({ id: "minji", displayName: "김민지", role: "user", mustChangePassword: false });
    }
    if (path === "/projects") {
      return reply([{ id: "p", name: "Platform" }]);
    }
    if (path === "networks") {
      return reply([{ id: "net-1", projectId: "p", name: "app", cidr: "10.20.0.0/16", status: "Ready", createdAt }]);
    }
    if (path === "networks/net-1/subnets") {
      const subnet = { networkId: "net-1", projectId: "p", gateway: "", status: "Ready", createdAt };
      return reply([
        { ...subnet, id: "pub", name: "web", cidr: "10.20.1.0/24", type: "public" },
        { ...subnet, id: "priv", name: "db", cidr: "10.20.2.0/24", type: "private" },
      ]);
    }
    if (path === "security-groups") {
      const group = { projectId: "p", networkId: "net-1", networkName: "app", description: "", inboundRuleCount: 1, outboundRuleCount: 1, vmCount: 0, containerCount: 1, createdAt };
      return reply([
        { ...group, id: "sg-1", name: "default", isDefault: true },
        { ...group, id: "sg-2", name: "web", isDefault: false },
      ]);
    }
    if (path === "floating-ips" && method === "POST") {
      return reply({ id: "ip-new", projectId: "p", address: "203.0.113.20", status: "Available", createdAt, target: null }, 201);
    }
    if (path.startsWith("floating-ips/") && state.attachFails) {
      return route.fulfill({ status: 502, json: { error: { code: "FLOATING_IP_PROVISION_FAILED", message: "" } } });
    }
    if (path === "containers" && method === "POST") {
      const made = container(request.postDataJSON().name, { status: "Creating", startedAt: null });
      state.containers.push(made);
      return reply(made, 201);
    }
    if (path === "containers") {
      return reply(state.containers);
    }
    const [, id, action] = /^containers\/([^/]+)(?:\/(.*))?$/.exec(path) ?? [];
    const found = state.containers.find((item) => item.id === id);
    if (id && !found) {
      return route.fulfill({ status: 404, json: { error: { code: "CONTAINER_NOT_FOUND", message: "" } } });
    }
    if (found && action === "logs") {
      if (state.logFails) {
        return route.fulfill({ status: 502, json: { error: { code: "CONTAINER_LOGS_UNAVAILABLE", message: "" } } });
      }
      return route.fulfill({ contentType: "text/plain", body: state.log });
    }
    if (found && method === "GET") {
      return reply(found);
    }
    if (found) {
      if (method === "DELETE") {
        state.containers = state.containers.filter((item) => item !== found);
      } else if (action === "stop" || action === "start") {
        found.status = action === "stop" ? "Stopped" : "Running";
      } else if (action === "image") {
        found.image = request.postDataJSON().image;
      }
      return reply(found, action === "security-groups" ? 200 : 202);
    }
    return reply([]);
  });
  return state;
}

const field = (page: Page, name: string) => page.getByLabel(name, { exact: true });

test("the list says why, and acts on the containers an action fits", async ({ page }) => {
  const state = await serve(page, [
    container("web", { floatingIp: { id: "ip-1", address: "203.0.113.9" } }),
    container("api", { status: "Restarting", exitCode: 1, restartCount: 7, image: "ghcr.io/acme/api:2.4.0" }),
    container("db-migrate", { status: "Exited", exitCode: 0, cpuMillis: 250, memoryBytes: 1.25 * GB, restartPolicy: "never" }),
    container("worker", { status: "Error", reason: "IMAGE_PULL_FAILED" }),
    container("old-test", { status: "Stopped" }),
  ]);
  await page.goto("/projects/p");
  await page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "컨테이너" }).click();
  await expect(page.getByRole("heading", { name: "컨테이너", exact: true })).toBeVisible();
  const row = (name: string) => page.getByRole("row").filter({ has: page.getByRole("link", { name, exact: true }) });
  await expect(row("web")).toContainText("0.5 vCPU · 1 GB");
  await expect(row("web")).toContainText("203.0.113.9");
  await expect(row("api")).toContainText("종료 코드 1, 7번째");
  await expect(row("db-migrate")).toContainText("종료됨종료 코드 0");
  await expect(row("db-migrate")).toContainText("0.25 vCPU · 1.25 GB");
  await expect(row("worker")).toContainText("이미지를 받지 못함");

  await field(page, "상태 필터").selectOption({ label: "오류" });
  await expect(page.getByRole("checkbox", { name: /선택$/ })).toHaveCount(2);
  await field(page, "상태 필터").selectOption({ label: "모든 상태" });
  for (const name of ["web", "db-migrate", "old-test"]) {
    await page.getByRole("checkbox", { name: `${name} 선택` }).check();
  }
  await expect(page.getByText("3개 선택됨")).toBeVisible();
  await shot(page, "ctr-list");
  await page.getByRole("button", { name: "작업" }).click();
  await page.getByRole("menuitem", { name: /^시작/ }).click();
  await expect.poll(() => state.calls.map((item) => item.call).sort()).toEqual(["POST containers/id-db-migrate/start", "POST containers/id-old-test/start"]);

  state.calls = [];
  await page.getByRole("button", { name: "작업" }).click();
  await page.getByRole("menuitem", { name: /^삭제/ }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText("플로팅 IP 203.0.113.9 연결 끊김")).toBeVisible();
  await shot(page, "ctr-delete");
  await dialog.getByRole("button", { name: "3개 삭제" }).click();
  await expect(dialog).toBeHidden();
  expect(state.calls).toHaveLength(3);
  await expect(row("web")).toHaveCount(0);
  await expect(row("api")).toBeVisible();
});

test("the create page checks what is typed and sends the command and variables as they are meant", async ({ page }) => {
  const state = await serve(page, []);
  state.attachFails = true;
  await page.goto("/projects/p/containers");
  await page.getByRole("button", { name: "컨테이너 만들기" }).click();
  const submit = page.getByRole("button", { name: "만들기", exact: true });
  await expect(submit).toBeDisabled();
  await field(page, "이름").fill("web");
  await field(page, "이미지 주소").fill("https://nginx");
  await expect(page.getByText("http:// 나 https:// 없이 넣으세요")).toBeVisible();
  await field(page, "이미지 주소").fill("nginx:1.27");
  await expect(submit).toBeEnabled();
  await field(page, "이름").fill("Web_1");
  await expect(submit).toBeDisabled();
  await field(page, "이름").fill("web");

  await page.getByRole("tab", { name: "직접 입력" }).click();
  await field(page, "vCPU").fill("0.3");
  await expect(submit).toBeDisabled();
  await field(page, "vCPU").fill("1.25");
  await field(page, "메모리 (GB)").fill("0.75");
  await expect(submit).toBeEnabled();

  await field(page, "서브넷").selectOption({ label: "db · 프라이빗 (10.20.2.0/24)" });
  await expect(field(page, "플로팅 IP")).toBeDisabled();
  await field(page, "서브넷").selectOption({ label: "web · 퍼블릭 (10.20.1.0/24)" });
  await field(page, "플로팅 IP").selectOption({ label: "새로 할당" });
  await page.getByRole("checkbox", { name: /^default/ }).uncheck();
  await expect(submit).toBeDisabled();
  await page.getByRole("checkbox", { name: /^web/ }).check();

  await field(page, "재시작 정책").selectOption({ label: "실패 시" });
  await field(page, "실행 명령").fill(`sh -c "echo 'a  b' \\"$HOME\\"`);
  await expect(page.getByText("따옴표가 닫히지 않았습니다")).toBeVisible();
  await expect(submit).toBeDisabled();
  await field(page, "실행 명령").fill(`sh -c "echo 'a  b' \\"$HOME\\"" ''`);
  const add = page.getByRole("button", { name: "환경 변수 추가" });
  await add.click();
  await add.click();
  await add.click();
  await field(page, "1번째 환경 변수 이름").fill("TZ");
  await field(page, "1번째 환경 변수 값").fill("Asia/Seoul ");
  await field(page, "2번째 환경 변수 이름").fill("TZ");
  await expect(page.getByText("이미 있는 이름")).toHaveCount(2);
  await field(page, "2번째 환경 변수 이름").fill("1X");
  await expect(page.getByText(/숫자로 시작할 수 없습니다/)).toBeVisible();
  await expect(submit).toBeDisabled();
  await page.getByRole("button", { name: "2번째 환경 변수 빼기" }).click();
  await shot(page, "ctr-create");
  await submit.click();

  await expect(page.getByRole("heading", { name: "web", exact: true })).toBeVisible();
  await expect(page.getByText("컨테이너는 만들었지만 플로팅 IP가 연결되지 않았습니다")).toBeVisible();
  expect(state.calls[0]).toEqual({
    call: "POST containers",
    body: {
      name: "web", image: "nginx:1.27", cpuMillis: 1250, memoryBytes: 0.75 * GB, subnetId: "pub", securityGroupIds: ["sg-2"], restartPolicy: "on_failure",
      command: ["sh", "-c", `echo 'a  b' "$HOME"`, ""], env: [{ name: "TZ", value: "Asia/Seoul " }],
    },
  });
  expect(state.calls[2]).toEqual({ call: "PUT floating-ips/ip-new/target", body: { type: "container", id: "id-web" } });
});

test("the detail page changes the image and groups, and stops, starts and deletes", async ({ page }) => {
  const state = await serve(page, [
    container("web", { command: ["sh", "-c", `echo "a b"`], env: [{ name: "TZ", value: "Asia/Seoul" }], exitCode: 137, restartCount: 1 }),
  ]);
  await page.goto("/projects/p/containers/id-web");
  await expect(page.getByText(`sh -c "echo \\"a b\\""`)).toBeVisible();
  await expect(page.getByText("1 (마지막 종료 코드 137)")).toBeVisible();
  await expect(page.getByRole("row", { name: "TZ Asia/Seoul" })).toBeVisible();
  await shot(page, "ctr-detail");
  const dialog = page.getByRole("dialog");
  await page.getByRole("button", { name: "이미지 변경" }).click();
  await shot(page, "ctr-image");
  await dialog.getByLabel("이미지 주소").fill("nginx:1.28");
  await dialog.getByRole("button", { name: "변경", exact: true }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByText("nginx:1.28")).toBeVisible();
  await page.getByRole("button", { name: "보안 그룹 변경" }).click();
  await dialog.getByRole("checkbox", { name: /^web/ }).check();
  await dialog.getByRole("button", { name: "저장" }).click();
  await expect(dialog).toBeHidden();
  await page.getByRole("button", { name: "중지" }).click();
  await expect(dialog.getByText("컨테이너 안의 파일과 로그가 사라집니다.")).toBeVisible();
  await dialog.getByRole("button", { name: "1개 중지" }).click();
  await expect(page.getByText("중지됨")).toBeVisible();
  await expect(page.getByRole("button", { name: "다시 시작" })).toBeDisabled();
  await page.getByRole("button", { name: "시작", exact: true }).click();
  await expect(page.getByText("실행 중")).toBeVisible();
  await page.getByRole("button", { name: "삭제" }).click();
  await dialog.getByRole("button", { name: "1개 삭제" }).click();
  await expect(page.getByText("컨테이너가 없습니다")).toBeVisible();
  expect(state.calls).toEqual([
    { call: "PUT containers/id-web/image", body: { image: "nginx:1.28" } },
    { call: "PUT containers/id-web/security-groups", body: { securityGroupIds: ["sg-1", "sg-2"] } },
    { call: "POST containers/id-web/stop", body: undefined },
    { call: "POST containers/id-web/start", body: undefined },
    { call: "DELETE containers/id-web", body: undefined },
  ]);
});

test("an error is explained, and a private subnet takes no floating IP", async ({ page }) => {
  const state = await serve(page, [container("worker", { status: "Error", reason: "IMAGE_PULL_FAILED", subnetType: "private", startedAt: null })]);
  await page.goto("/projects/p/containers/id-worker");
  await expect(page.getByRole("alert")).toContainText("이미지를 받지 못했습니다");
  await expect(page.getByRole("alert")).toContainText("nginx:1.27");
  await expect(page.getByText("프라이빗 서브넷이라 연결할 수 없음")).toBeVisible();
  await shot(page, "ctr-error");
  Object.assign(state.containers[0], { reason: "START_FAILED", message: `exec: "nope": not found` });
  await expect(page.getByRole("alert")).toContainText(`exec: "nope": not found`);
  await page.getByRole("tab", { name: "로그" }).click();
  await expect(page.getByText("GET / 200")).toBeVisible();
  await page.getByRole("tab", { name: "콘솔" }).click();
  await expect(page.getByText("컨테이너가 아직 시작하지 않았습니다")).toBeVisible();
  state.containers = [];
  await expect(page.getByText("컨테이너를 찾을 수 없습니다")).toBeVisible();
});

test("the log is read again while the container runs, and the console sends its size, keys and says when there is no shell", async ({ page }) => {
  const state = await serve(page, [container("web")]);
  const got: (string | Buffer)[] = [];
  let socket: WebSocketRoute | undefined;
  await page.routeWebSocket(/containers\/id-web\/console\/stream/, (ws) => {
    socket = ws;
    ws.onMessage((message) => {
      got.push(message);
    });
    ws.send(Buffer.from("/ # "));
  });
  await page.goto("/projects/p/containers/id-web/logs");
  const log = page.getByLabel("로그", { exact: true }).and(page.locator("pre"));
  await expect(log).toHaveText("started\nGET / 200\n");
  // A failure goes away with the next answer, also when the new run has printed nothing yet.
  state.logFails = true;
  await expect(page.getByText("로그를 읽지 못했습니다")).toBeVisible();
  state.logFails = false;
  state.log = "";
  await expect(page.getByText("아직 출력이 없습니다")).toBeVisible();
  await expect(page.getByText("로그를 읽지 못했습니다")).toBeHidden();
  state.log = "started\n\u001b[32mGET /new 200\u001b[0m\n";
  await expect(log).toHaveText("started\nGET /new 200\n");
  await shot(page, "ctr-logs");

  await page.getByRole("tab", { name: "콘솔" }).click();
  await expect(page.getByText("연결됨")).toBeVisible();
  await expect.poll(() => got.find((message) => typeof message === "string")).toMatch(/^\{"cols":\d+,"rows":\d+\}$/);
  await page.keyboard.type("ls");
  await expect.poll(() => got.filter((message) => typeof message !== "string").join("")).toBe("ls");
  await shot(page, "ctr-console");
  const sizes = () => got.filter((message) => typeof message === "string").length;
  const before = sizes();
  await page.setViewportSize({ width: 1100, height: 900 });
  await expect.poll(sizes).toBeGreaterThan(before);

  await socket!.close({ code: 1000 });
  await page.getByRole("button", { name: "다시 연결" }).click();
  await expect(page.getByText("연결됨")).toBeVisible();
  await socket!.close({ code: 4404 });
  await expect(page.getByText("이 이미지에는 셸이 없어 콘솔을 쓸 수 없습니다")).toBeVisible();
  await expect(page.getByRole("button", { name: "새 창에서 열기" })).toBeDisabled();
});

test("a cluster without containers does not offer them", async ({ page }) => {
  await serve(page, [], { containers: false });
  await page.goto("/projects/p/containers");
  await expect(page.getByText("이 클러스터는 컨테이너를 실행할 수 없습니다")).toBeVisible();
  await expect(page.getByRole("button", { name: "컨테이너 만들기" })).toBeDisabled();
  await expect(page.getByRole("navigation", { name: "주 메뉴" }).getByRole("link", { name: "컨테이너" })).toHaveCount(0);
  await page.goto("/projects/p/subnets");
  await expect(page.getByRole("cell", { name: "가상 머신", exact: true })).toBeVisible();
  await expect(page.getByRole("cell", { name: "컨테이너", exact: true })).toHaveCount(0);
});
