// Parts of a resource list page: one card whose header holds the title, count and actions, a filter row and a
// table whose rows can be checked.
import { ChevronDown } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import type { CSSProperties, ReactNode } from "react";
import { useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";

export function Breadcrumbs({ crumbs }: { crumbs: Array<{ label: string; to?: string }> }) {
  return (
    <nav className="crumbs" aria-label="breadcrumb">
      {crumbs.map((crumb, index) => (
        <span key={`${crumb.label}-${index}`}>
          {crumb.to ? <Link to={crumb.to}>{crumb.label}</Link> : <span aria-current="page">{crumb.label}</span>}
        </span>
      ))}
    </nav>
  );
}

// ListCard is the whole list: its title is the page heading. The count sits beside the heading, not in it, so the
// heading's name stays the resource name.
export function ListCard({
  title,
  count,
  description,
  actions,
  tabs,
  filters,
  selected,
  children,
  footer,
}: {
  title: string;
  count?: number;
  description?: ReactNode;
  actions?: ReactNode; // the create button goes last, at the right edge
  tabs?: ReactNode;
  filters?: ReactNode;
  selected?: ReactNode; // "N selected", at the right of the filter row
  children: ReactNode;
  footer?: ReactNode;
}) {
  const id = useId();
  return (
    <section className="card list-card" aria-labelledby={id}>
      <header className="list-card-header">
        <div className="list-card-heading">
          <div className="list-card-title-row">
            <h1 id={id}>{title}</h1>
            {count !== undefined && <span className="list-card-count">({count})</span>}
          </div>
          {description && <p className="list-card-description">{description}</p>}
        </div>
        {actions && <div className="list-card-actions">{actions}</div>}
      </header>
      {tabs && <div className="list-card-tabs">{tabs}</div>}
      {(filters || selected) && (
        <div className="list-card-filters">
          {filters}
          <span className="toolbar-spacer" />
          {selected && <span className="muted small">{selected}</span>}
        </div>
      )}
      <div className="list-card-body">{children}</div>
      {footer && <div className="table-footer">{footer}</div>}
    </section>
  );
}

// useSelection keeps the checked rows of a list. Only rows still shown count, so a row that disappears or is
// filtered out is never acted on.
export function useSelection<T>(visible: T[], idOf: (item: T) => string) {
  const [ids, setIds] = useState<Set<string>>(new Set());
  // A pick hidden by a filter, search or tab is dropped, so it never comes back unnoticed when the filter is cleared.
  const visibleKey = visible.map(idOf).join("\n");
  useEffect(() => {
    const shown = new Set(visibleKey ? visibleKey.split("\n") : []);
    setIds((current) => {
      const kept = [...current].filter((id) => shown.has(id));
      return kept.length === current.size ? current : new Set(kept);
    });
  }, [visibleKey]);
  const picked = visible.filter((item) => ids.has(idOf(item)));
  const allPicked = visible.length > 0 && picked.length === visible.length;
  return {
    picked,
    allPicked,
    isPicked: (item: T) => ids.has(idOf(item)),
    toggle: (item: T) =>
      setIds((current) => {
        const next = new Set(current);
        const id = idOf(item);
        if (next.has(id)) {
          next.delete(id);
        } else {
          next.add(id);
        }
        return next;
      }),
    toggleAll: () =>
      setIds((current) => {
        const next = new Set(current);
        for (const item of visible) {
          if (allPicked) {
            next.delete(idOf(item));
          } else {
            next.add(idOf(item));
          }
        }
        return next;
      }),
    clear: () => setIds(new Set()),
  };
}

export type MenuItem = {
  label: string;
  hint?: string; // how many picks the action applies to
  icon?: LucideIcon;
  disabled?: boolean;
  danger?: boolean;
  separatorBefore?: boolean;
  onSelect: () => void;
};

// ActionMenu is a button that opens a list of actions, for when a list has more actions than fit as buttons. With an
// icon it is a small button for a table row, named by label.
export function ActionMenu({
  label,
  icon: Icon,
  header,
  items,
  disabled,
  loading,
}: {
  label: string;
  icon?: LucideIcon;
  header?: ReactNode;
  items: MenuItem[];
  disabled?: boolean;
  loading?: boolean;
}) {
  const [open, setOpen] = useState(false);
  // A table cuts off what sticks out of it, so the menu of a row is placed on the window.
  const [place, setPlace] = useState<CSSProperties>();
  useEffect(() => {
    if (!open || !Icon) {
      return;
    }
    const close = () => setOpen(false);
    window.addEventListener("scroll", close, true);
    window.addEventListener("resize", close);
    return () => {
      window.removeEventListener("scroll", close, true);
      window.removeEventListener("resize", close);
    };
  }, [open, Icon]);
  const ref = useRef<HTMLDivElement>(null);
  const menuId = useId();
  useEffect(() => {
    if (!open) {
      return;
    }
    const enabledItems = () => [...(ref.current?.querySelectorAll<HTMLButtonElement>("[role=menuitem]:not(:disabled)") ?? [])];
    enabledItems()[0]?.focus();
    const onDown = (event: MouseEvent) => {
      if (!ref.current?.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setOpen(false);
        ref.current?.querySelector<HTMLButtonElement>("[aria-haspopup]")?.focus();
        return;
      }
      const items = enabledItems();
      const at = items.indexOf(document.activeElement as HTMLButtonElement);
      const to = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: items.length - 1 }[event.key];
      if (to !== undefined && items.length > 0) {
        event.preventDefault();
        items[(to + items.length) % items.length].focus();
      }
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  useEffect(() => {
    if (disabled) {
      setOpen(false);
    }
  }, [disabled]);
  return (
    <div
      className="menu"
      ref={ref}
      onBlur={(event) => {
        // Tabbing out of the menu closes it.
        if (open && !ref.current?.contains(event.relatedTarget as Node | null)) {
          setOpen(false);
        }
      }}
    >
      <button
        type="button"
        className={Icon ? "icon-btn icon-btn-ghost" : "btn btn-secondary btn-md"}
        aria-label={Icon && label}
        title={Icon && label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        disabled={disabled || loading}
        onClick={(event) => {
          if (Icon) {
            const button = event.currentTarget.getBoundingClientRect();
            const right = document.documentElement.clientWidth - button.right;
            const above = button.bottom + 6 + 12 + 36 * items.length > window.innerHeight;
            setPlace({ position: "fixed", right, ...(above ? { top: "auto", bottom: window.innerHeight - button.top + 6 } : { top: button.bottom + 6 }) });
          }
          setOpen((value) => !value);
        }}
      >
        {Icon ? (
          <Icon size={16} aria-hidden />
        ) : (
          <>
            {label}
            <ChevronDown size={16} aria-hidden />
          </>
        )}
      </button>
      {open && (
        <div className="menu-list" role="menu" id={menuId} aria-label={label} style={place}>
          {header && <div className="menu-header">{header}</div>}
          {items.map((item) => (
            <div key={item.label} role="none">
              {item.separatorBefore && <div className="menu-separator" role="separator" />}
              <button
                type="button"
                role="menuitem"
                className={`menu-item${item.danger ? " menu-item-danger" : ""}`}
                disabled={item.disabled}
                onClick={() => {
                  setOpen(false);
                  ref.current?.querySelector<HTMLButtonElement>("[aria-haspopup]")?.focus();
                  item.onSelect();
                }}
              >
                {item.icon && <item.icon size={16} aria-hidden />}
                <span className="menu-item-label">{item.label}</span>
                {item.hint && <span className="menu-item-hint">{item.hint}</span>}
              </button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
