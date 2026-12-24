import { expect, test } from "@playwright/test";

// Makes, uses and deletes a container on a real cluster, through the console only. It is skipped where there are none.
const stamp = Date.now() % 100000;
const vpcName = `uictr${stamp}`;
const project = "platform";
const api = `/api/v1/projects/${project}`;
const networkId = `${project}-${vpcName}`;

test.skip(!process.env.KLOUDIA_UI_URL, "needs a deployed console");

test.afterAll(async ({ request }) => {
  const list = async () => (await (await request.get(`${api}/containers?networkId=${networkId}`)).json()).data ?? [];
  for (const { id } of await list()) {
    await request.delete(`${api}/containers/${id}`);
  }
  await expect.poll(async () => (await list()).length, { timeout: 2 * 60 * 1000 }).toBe(0);
  const subnets = (await (await request.get(`${api}/networks/${networkId}/subnets`)).json()).data ?? [];
  for (const { id } of subnets) {
    await request.delete(`${api}/networks/${networkId}/subnets/${id}`);
  }
  await request.delete(`${api}/networks/${networkId}`);
});

test("make a container, use its log and console, change its image, stop, start and delete it", async ({ page, request }) => {
  const health = await (await request.get("/api/v1/health")).json();
  test.skip(!health.containers, "the cluster runs no containers");
  const shot = (name: string) => (process.env.SHOTS ? page.screenshot({ path: `${process.env.SHOTS}/real-${name}.png`, fullPage: true }) : undefined);
  await page.addInitScript(() => window.localStorage.setItem("kloudia-language", "ko"));
  const made = await request.post(`${api}/networks`, {
    data: { name: vpcName, cidr: "10.194.0.0/16", subnets: [{ name: "a", cidr: "10.194.1.0/24", type: "public" }] },
  });
  expect(made.status()).toBe(201);

  await page.goto(`/projects/${project}/containers/new`);
  await page.getByLabel("이름", { exact: true }).fill(`web${stamp}`);
  await page.getByLabel("이미지 주소").fill("docker.io/library/nginx:1.27-alpine");
  await page.getByLabel("VPC", { exact: true }).selectOption({ label: `${vpcName} (10.194.0.0/16)` });
  await page.getByRole("button", { name: "환경 변수 추가" }).click();
  await page.getByLabel("1번째 환경 변수 이름").fill("GREETING");
  await page.getByLabel("1번째 환경 변수 값").fill("안녕 $(HOME)");
  await page.getByRole("button", { name: "만들기", exact: true }).click();
  const running = page.getByText("실행 중", { exact: true });
  await expect(running).toBeVisible({ timeout: 3 * 60 * 1000 });
  await shot("detail");

  await page.getByRole("tab", { name: "로그" }).click();
  await expect(page.locator("pre.container-log")).toContainText("start worker process");
  await shot("logs");

  await page.getByRole("tab", { name: "콘솔" }).click();
  await expect(page.getByText("연결됨")).toBeVisible();
  const terminal = page.getByTestId("terminal").locator(".xterm-rows");
  await expect(terminal).toContainText("#");
  // busybox asks the terminal where the cursor is and loses what is typed in the same instant as the answer.
  await page.waitForTimeout(1000);
  await page.keyboard.type("echo $((40+2)) $GREETING\n");
  await expect(terminal).toContainText("42 안녕 $(HOME)");
  await shot("console");

  const dialog = page.getByRole("dialog");
  await page.getByRole("tab", { name: "개요" }).click();
  await page.getByRole("button", { name: "이미지 변경" }).click();
  await dialog.getByLabel("이미지 주소").fill("docker.io/library/nginx:1.28-alpine");
  await dialog.getByRole("button", { name: "변경", exact: true }).click();
  await expect(page.getByText("다시 시작하는 중", { exact: true })).toBeVisible();
  await expect(running).toBeVisible({ timeout: 3 * 60 * 1000 });

  await page.getByRole("button", { name: "중지", exact: true }).click();
  await dialog.getByRole("button", { name: "1개 중지" }).click();
  await expect(page.getByText("중지됨", { exact: true })).toBeVisible({ timeout: 60 * 1000 });
  await page.getByRole("button", { name: "시작", exact: true }).click();
  await expect(running).toBeVisible({ timeout: 3 * 60 * 1000 });

  await page.goto(`/projects/${project}/containers`);
  await page.getByRole("checkbox", { name: `web${stamp} 선택` }).check();
  await shot("list");
  await page.getByRole("button", { name: "작업" }).click();
  await page.getByRole("menuitem", { name: /^삭제/ }).click();
  await dialog.getByRole("button", { name: "1개 삭제" }).click();
  await expect(page.getByRole("link", { name: `web${stamp}` })).toBeHidden({ timeout: 60 * 1000 });
});
