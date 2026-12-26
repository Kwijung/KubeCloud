import { lazy, Suspense } from "react";
import type { ComponentProps } from "react";
import { useI18n } from "../i18n";
import { Empty, Spinner } from "../ui";

// noVNC is loaded when a screen is first shown, not with the rest of the console.
const LazyScreenConsole = lazy(() => import("./VMScreen").then((m) => ({ default: m.ScreenConsole })));

export function ScreenConsole(props: ComponentProps<typeof LazyScreenConsole>) {
  const { t } = useI18n();
  return (
    <Suspense fallback={<Empty title={<Spinner label={t.loading} />} />}>
      <LazyScreenConsole {...props} />
    </Suspense>
  );
}
