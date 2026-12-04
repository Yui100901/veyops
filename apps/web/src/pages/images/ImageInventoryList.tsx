import { Children, useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { ChevronDown, ChevronUp } from 'lucide-react';

export function ImageInventoryList({
  label,
  columns,
  selectable,
  expandable,
  children,
  emptyMessage,
}: {
  label: string;
  columns: readonly string[];
  selectable?: boolean;
  expandable?: boolean;
  children: ReactNode;
  emptyMessage: ReactNode;
}) {
  if (!Children.count(children))
    return emptyMessage ? <p className="mini-empty">{emptyMessage}</p> : null;
  return (
    <div className="table-scroll">
      <table className="image-inventory" aria-label={label}>
        <thead>
          <tr>
            {selectable && <th scope="col">选择</th>}
            {columns.map((column) => (
              <th key={column} scope="col">
                {column}
              </th>
            ))}
            {expandable && <th scope="col" aria-label="镜像详情" />}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

export function ImageInventoryRow({
  name,
  nameContent,
  selection,
  located = false,
  children,
  details,
}: {
  name: string;
  nameContent?: ReactNode;
  selection?: {
    label: string;
    checked: boolean;
    disabled?: boolean;
    onChange: (checked: boolean) => void;
  };
  located?: boolean;
  children?: ReactNode;
  details?: { label: string; render: () => ReactNode };
}) {
  const [open, setOpen] = useState(located);
  const row = useRef<HTMLTableRowElement>(null);
  const detailsId = useId();
  useEffect(() => {
    if (located) row.current?.scrollIntoView({ block: 'nearest' });
  }, [located]);
  const Chevron = open ? ChevronUp : ChevronDown;
  return (
    <>
      <tr ref={row} className="image-summary-row" aria-current={located || undefined}>
        {selection && (
          <td className="image-check">
            <input
              type="checkbox"
              aria-label={selection.label}
              checked={selection.checked}
              disabled={selection.disabled}
              onChange={(event) => selection.onChange(event.target.checked)}
            />
          </td>
        )}
        <td className="image-name">{nameContent ?? <strong title={name}>{name}</strong>}</td>
        {children}
        {details && (
          <td className="image-disclosure">
            <button
              type="button"
              className="button secondary small"
              aria-label={(open ? '收起' : '展开') + details.label}
              aria-expanded={open}
              aria-controls={open ? detailsId : undefined}
              onClick={() => setOpen(!open)}
            >
              {open ? '收起' : '详情'} <Chevron size={14} aria-hidden="true" />
            </button>
          </td>
        )}
      </tr>
      {details && open && (
        <tr id={detailsId} className="image-detail-row">
          <td colSpan={2 + Number(Boolean(selection)) + Children.count(children)}>
            {details.render()}
          </td>
        </tr>
      )}
    </>
  );
}
