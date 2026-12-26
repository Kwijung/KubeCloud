import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

// Login, admin mode and the account screens with the API answered here: what they send and where they lead. What the
// API lets through is tested in the backend.
type Me = { id: string; displayName: string; role: string; mustChangePassword: boolean };
type Reply = { status: number; code?: string; data?: unknown };

const admin: Me = { id: "admin", displayName: "관리자", role: "admin", mustChangePassword: false };
const minji: Me = { id: "minji", displayName: "김민지", role: "user", mustChangePassword: false };
const createdAt = "2026-12-24T05:20:00Z";
const platform = { id: "platform", name: "Platform", description: "Shared platform", createdAt, memberCount: 1, vmCount: 4, containerCount: 2 };
const data = { id: "data", name: "Data", description: "", createdAt, memberCount: 0, vmCount: 0, containerCount: 0 };
const user = (id: string, displayName: string, fields: object = {}) => ({
  id, displayName, role: "user", disabled: false, mustChangePassword: false, createdAt, lastLoginAt: createdAt, projects: [], ...fields,
});

const shot = async (page: Page, name: string) => {
  if (process.env.SHOTS) {
    await page.screenshot({ path: `${process.env.SHOTS}/${name}.png` });
  }
};

async function serve(page: Page, me: Me | null, overrides: Record<string, (body: Record<string, unknown>) => Reply> = {}) {
  const state = {
    me,
    projects: [data, platform] as (typeof platform)[],
    users: [
      user("admin", "관리자", { role: "admin" }),
      user("minji", "김민지", { projects: [{ id: "platform", name: "Platform" }] }),
      user("dohyun", "최도현", { lastLoginAt: null }),
      user("seoyeon", "이서연", { disabled: true }),
    ],
    calls: [] as { call: string; body?: Record<string, unknown> }[],
    overrides,
  };
  await page.addInitScript(() => window.localStorage.setItem("fjord-language", "ko"));
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const call = `${request.method()} ${new URL(request.url()).pathname.replace("/api/v1", "")}`;
    const body = (request.postDataJSON() ?? {}) as Record<string, unknown>;
    if (request.method() !== "GET") {
      state.calls.push({ call, body });
    }
    const reply = ({ status, code, data }: Reply) =>
      status === 204 ? route.fulfill({ status }) : route.fulfill({ status, json: code ? { error: { code, message: code } } : { data } });
    const ok = (data: unknown) => reply({ status: 200, data });
    if (state.overrides[call]) {
      return reply(state.overrides[call](body));
    }
    if (call === "GET /health") {
      return route.fulfill({ json: { status: "ok", containers: true, snapshots: true } });
    }
    if (call === "POST /auth/login") {
      state.me = body.id === "admin" ? admin : minji;
      return ok(state.me);
    }
    if (!state.me) {
      return reply({ status: 401, code: "LOGIN_REQUIRED" });
    }
    switch (call) {
      case "GET /auth/me":
        return ok(state.me);
      case "POST /auth/logout":
        state.me = null;
        return reply({ status: 204 });
      case "PUT /auth/password":
        state.me = { ...state.me, mustChangePassword: false };
        return reply({ status: 204 });
      case "GET /projects":
      case "GET /admin/projects":
        return ok(state.projects);
      case "GET /admin/projects/platform":
        return ok(platform);
      case "GET /admin/projects/platform/members":
        return ok([{ id: "minji", displayName: "김민지", disabled: false, addedAt: createdAt }]);
      case "GET /admin/users":
        return ok(state.users);
      case "PATCH /admin/users/minji":
        return ok(state.users[1]);
      case "GET /preflight":
        return ok({ status: "ready", checks: [] });
    }
    return request.method() === "GET" ? ok([]) : reply({ status: 204 });
  });
  return state;
}

const menu = (page: Page) => page.getByRole("navigation", { name: "주 메뉴" });

async function login(page: Page, id: string) {
  await page.getByLabel("아이디").fill(id);
  await page.getByLabel("비밀번호").fill("correct horse");
  await page.getByRole("button", { name: "로그인" }).click();
}

test("login comes first and leads back to the page asked for", async ({ page }) => {
  const state = await serve(page, null, { "POST /auth/login": () => ({ status: 401, code: "LOGIN_FAILED" }) });
  await page.goto("/projects/platform/volumes");
  await expect(page).toHaveURL(/\/login\?next=%2Fprojects%2Fplatform%2Fvolumes$/);
  await login(page, "minji");
  await expect(page.getByRole("alert")).toHaveText("아이디 또는 비밀번호가 맞지 않습니다.");
  await expect(page.getByLabel("비밀번호")).toHaveValue("");
  await shot(page, "login-failed");
  state.overrides["POST /auth/login"] = () => ({ status: 429, code: "LOGIN_LOCKED" });
  await login(page, "minji");
  await expect(page.getByRole("alert")).toHaveText("로그인에 여러 번 실패했습니다. 5분 뒤에 다시 시도하세요.");
  delete state.overrides["POST /auth/login"];
  await page.getByLabel("로그인 상태 유지").check();
  await login(page, "minji");
  await expect(page).toHaveURL(/\/projects\/platform\/volumes$/);
  expect(state.calls.at(-1)?.body).toEqual({ id: "minji", password: "correct horse", remember: true });
});

for (const next of ["//evil.example/x", "/\\evil.example", "https://evil.example", "/.//evil.example", "/login?next=/login", "javascript:alert(1)"]) {
  test(`login does not lead to ${next}`, async ({ page }) => {
    await serve(page, null);
    await page.goto(`/login?next=${encodeURIComponent(next)}`);
    await login(page, "minji");
    await expect(page).toHaveURL(/^http:\/\/[^/]+\/projects\/data$/);
  });
}

test("a temporary password has to be changed before anything else", async ({ page }) => {
  const state = await serve(page, { ...minji, mustChangePassword: true });
  await page.goto("/projects/platform/volumes");
  await expect(page.getByText("임시 비밀번호를 바꿔야 계속할 수 있습니다.")).toBeVisible();
  await expect(page.getByRole("button", { name: "로그아웃" })).toBeVisible();
  const submit = page.getByRole("button", { name: "변경", exact: true });
  await page.getByLabel("현재 비밀번호").fill("kT7m-Rq2x-Vb9d");
  await page.getByLabel("새 비밀번호", { exact: true }).fill("a new password");
  await page.getByLabel("새 비밀번호 확인").fill("a new passwor");
  await expect(submit).toBeDisabled();
  await shot(page, "password");
  await page.getByLabel("새 비밀번호 확인").fill("a new password");
  await submit.click();
  await expect(page).toHaveURL(/\/projects\/platform\/volumes$/);
  expect(state.calls).toEqual([{ call: "PUT /auth/password", body: { current: "kT7m-Rq2x-Vb9d", new: "a new password" } }]);
});

test("admin mode has a menu of its own", async ({ page }) => {
  await serve(page, admin);
  await page.goto("/projects/platform/volumes");
  await expect(menu(page).getByRole("link", { name: "볼륨" })).toBeVisible();
  await expect(menu(page).getByRole("link", { name: "클러스터" })).toHaveCount(0);
  await page.getByText("관리자 모드").click();
  await expect(page).toHaveURL(/\/admin\/cluster$/);
  await expect(menu(page).getByRole("link")).toHaveText(["클러스터", "머신 타입", "공용 이미지", "프로젝트", "사용자"]);
  await expect(page.getByLabel("프로젝트 선택")).toHaveCount(0);
  await shot(page, "admin-cluster");
  await page.getByRole("switch", { name: "관리자 모드" }).uncheck({ force: true });
  await expect(page).toHaveURL(/\/projects\/platform$/);
  await expect(page.getByLabel("프로젝트 선택")).toHaveValue("platform");
});

test("looking at a project in admin mode does not change the one to go back to", async ({ page }) => {
  await serve(page, admin);
  await page.goto("/projects/data/volumes");
  await page.getByText("관리자 모드").click();
  await menu(page).getByRole("link", { name: "프로젝트" }).click();
  await page.getByRole("link", { name: "Platform" }).click();
  await expect(page.getByRole("heading", { name: "Platform" })).toBeVisible();
  await page.getByRole("switch", { name: "관리자 모드" }).uncheck({ force: true });
  await expect(page).toHaveURL(/\/projects\/data$/);
});

test("a user has no admin mode", async ({ page }) => {
  await serve(page, minji);
  await page.goto("/admin/users");
  await expect(page).toHaveURL(/\/projects\/data$/);
  await expect(page.getByRole("button", { name: "김민지" })).toBeVisible();
  await expect(page.getByRole("switch", { name: "관리자 모드" })).toHaveCount(0);
});

test("a user without a project is told so and can log out", async ({ page }) => {
  const state = await serve(page, minji);
  state.projects = [];
  await page.goto("/");
  await expect(page.getByText("속한 프로젝트가 없습니다. 관리자에게 요청하세요.")).toBeVisible();
  await shot(page, "no-project");
  await page.getByRole("button", { name: "김민지" }).click();
  await page.getByRole("menuitem", { name: "로그아웃" }).click();
  await expect(page).toHaveURL(/\/login/);
});

test("a project that is taken away stops being shown", async ({ page }) => {
  const state = await serve(page, minji);
  await page.goto("/projects/platform/volumes");
  await expect(page.getByRole("heading", { name: "볼륨" })).toBeVisible();
  state.projects = [data];
  state.overrides["GET /projects/platform/volumes"] = () => ({ status: 404, code: "PROJECT_NOT_FOUND" });
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange"))); // looks again when the tab is looked at
  await expect(page.getByText("프로젝트를 찾을 수 없습니다")).toBeVisible();
  await page.getByRole("link", { name: "대시보드로" }).click();
  await expect(page).toHaveURL(/\/projects\/data$/);
});

test("the next one to log in sees nothing of the last", async ({ page }) => {
  const state = await serve(page, admin);
  await page.goto("/admin/users");
  await expect(page.getByText("최도현")).toBeVisible();
  await page.getByRole("button", { name: "관리자", exact: true }).click();
  await page.getByRole("menuitem", { name: "로그아웃" }).click();
  await expect(page.getByRole("heading", { name: "로그인" })).toBeVisible();
  state.projects = [data];
  await login(page, "minji");
  await expect(page).toHaveURL(/\/projects\/data$/);
  await expect(page.getByLabel("프로젝트 선택").locator("option")).toHaveText(["Data"]);
});

test("a login in another tab after the session ended shows nothing of the last user", async ({ page }) => {
  const state = await serve(page, admin);
  await page.goto("/projects/platform/volumes");
  await expect(page.getByLabel("프로젝트 선택").locator("option")).toHaveText(["Data", "Platform"]);
  state.me = null;
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await expect(page).toHaveURL(/\/login/);
  state.me = minji;
  // Nothing new arrives, so what is shown could only come from before.
  state.overrides["GET /projects"] = () => ({ status: 500, code: "PROJECTS_UNAVAILABLE" });
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await expect(page.getByRole("button", { name: "김민지" })).toBeVisible();
  await expect(page.getByLabel("프로젝트 선택").locator("option")).toHaveCount(0);
});

test("an ended session leads to the login", async ({ page }) => {
  const state = await serve(page, admin);
  await page.goto("/admin/users");
  await expect(page.getByText("최도현")).toBeVisible();
  state.me = null;
  await menu(page).getByRole("link", { name: "프로젝트" }).click();
  await expect(page).toHaveURL(/\/login\?next=%2Fadmin%2Fprojects$/);
});

test("users: list, create, reset and disable", async ({ page }) => {
  const state = await serve(page, admin, {
    "POST /admin/users": (body) =>
      body.id === "minji"
        ? { status: 409, code: "USER_ID_TAKEN" }
        : { status: 201, data: { user: user(String(body.id), String(body.displayName)), temporaryPassword: "kT7m-Rq2x-Vb9d" } },
    "POST /admin/users/minji/reset-password": () => ({ status: 200, data: { temporaryPassword: "Aa2b-Cc3d-Ee4f" } }),
  });
  await page.goto("/admin/users");
  const row = (name: string) => page.getByRole("row", { name });
  await expect(row("최도현")).toContainText("첫 로그인 전");
  await expect(row("이서연")).toContainText("비활성화됨");
  await expect(row("김민지")).toContainText("Platform");
  await page.getByRole("button", { name: "관리자 작업" }).click();
  await expect(page.getByRole("menuitem", { name: /비활성화/ })).toBeDisabled();
  await expect(page.getByRole("menuitem", { name: /비밀번호 초기화/ })).toBeDisabled();
  await shot(page, "users-menu");
  await page.keyboard.press("Escape");

  await page.getByRole("button", { name: "사용자 만들기" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("아이디").fill("minji");
  await dialog.getByLabel("이름").fill("정하나");
  await dialog.getByLabel("Data").check();
  await shot(page, "users-create");
  await dialog.getByRole("button", { name: "만들기" }).click();
  await expect(dialog.getByRole("alert")).toHaveText("같은 아이디의 사용자가 이미 있습니다");
  await dialog.getByLabel("아이디").fill("Hana");
  await expect(dialog.getByRole("button", { name: "만들기" })).toBeDisabled();
  await dialog.getByLabel("아이디").fill("hana");
  await dialog.getByRole("button", { name: "만들기" }).click();
  await expect(page.getByTestId("temporary-password")).toHaveText("kT7m-Rq2x-Vb9d");
  expect(state.calls.at(-1)?.body).toEqual({ id: "hana", displayName: "정하나", role: "user", projectIds: ["data"] });
  await page.keyboard.press("Escape");
  await page.mouse.click(5, 500);
  await expect(page.getByTestId("temporary-password")).toBeVisible();
  await shot(page, "users-secret");
  await dialog.getByRole("button", { name: "닫기" }).click();
  await expect(dialog).toHaveCount(0);

  await page.getByRole("button", { name: "김민지 작업" }).click();
  await page.getByRole("menuitem", { name: "비밀번호 초기화" }).click();
  await dialog.getByRole("button", { name: "초기화" }).click();
  await expect(page.getByTestId("temporary-password")).toHaveText("Aa2b-Cc3d-Ee4f");
  await dialog.getByRole("button", { name: "닫기" }).click();

  await page.getByRole("button", { name: "김민지 작업" }).click();
  await page.getByRole("menuitem", { name: "비활성화" }).click();
  await dialog.getByRole("button", { name: "비활성화" }).click();
  await expect(dialog).toHaveCount(0);
  expect(state.calls.at(-1)).toEqual({ call: "PATCH /admin/users/minji", body: { disabled: true } });
});

test("projects: create, and members of one", async ({ page }) => {
  const state = await serve(page, admin, { "POST /admin/projects": () => ({ status: 201, data: platform }) });
  await page.goto("/admin/projects");
  await shot(page, "projects");
  await page.getByRole("button", { name: "프로젝트 만들기" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("이름").fill("Web");
  for (const bad of ["a-b", "2x", "public", "Web"]) {
    await dialog.getByLabel("프로젝트 ID").fill(bad);
    await expect(dialog.getByRole("button", { name: "만들기" })).toBeDisabled();
  }
  await dialog.getByLabel("프로젝트 ID").fill("web");
  await shot(page, "projects-create");
  await dialog.getByRole("button", { name: "만들기" }).click();
  await expect(dialog).toHaveCount(0);
  expect(state.calls.at(-1)?.body).toEqual({ id: "web", name: "Web", description: "" });

  await page.getByRole("link", { name: "Platform" }).click();
  await expect(page.getByRole("heading", { name: "Platform" })).toBeVisible();
  await page.getByRole("button", { name: "멤버 추가" }).click();
  // Not the admin, the member or the disabled one.
  await expect(dialog.getByRole("checkbox")).toHaveCount(1);
  await dialog.getByLabel("최도현").check();
  await shot(page, "members-add");
  await dialog.getByRole("button", { name: "추가" }).click();
  await expect(dialog).toHaveCount(0);
  expect(state.calls.at(-1)).toEqual({ call: "POST /admin/projects/platform/members", body: { userIds: ["dohyun"] } });
  await page.getByLabel("김민지 선택").check();
  await shot(page, "project-detail");
  await page.getByRole("button", { name: "제거" }).click();
  await dialog.getByRole("button", { name: "제거" }).click();
  await expect(dialog).toHaveCount(0);
  expect(state.calls.at(-1)?.call).toBe("DELETE /admin/projects/platform/members/minji");
});
