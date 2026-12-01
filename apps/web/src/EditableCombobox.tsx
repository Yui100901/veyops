import { ChevronDown } from 'lucide-react';
import {
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ComponentPropsWithoutRef,
  type CSSProperties,
  type KeyboardEvent,
} from 'react';
import { createPortal } from 'react-dom';
import './editable-combobox.css';

type Suggestion = { value: string; label?: string };

type Props = Omit<
  ComponentPropsWithoutRef<'input'>,
  'type' | 'value' | 'defaultValue' | 'onChange' | 'list'
> & {
  value: string;
  onChange: (value: string) => void;
  options: readonly Suggestion[];
  onOpen?: () => void;
  emptyLabel?: string;
};

const inset = 8;
const offset = 5;

export function EditableCombobox({
  value,
  onChange,
  options,
  onOpen,
  emptyLabel = '没有匹配项，可直接输入',
  disabled,
  readOnly,
  onFocus,
  onClick,
  onBlur,
  onKeyDown,
  ...inputProps
}: Props) {
  const id = useId();
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const openState = useRef(false);
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState<string>();
  const [activeValue, setActiveValue] = useState<string>();
  const [popup, setPopup] = useState<{ container: Element; style: CSSProperties }>();
  const enabled = !disabled && !readOnly;
  const term = query?.trim().toLocaleLowerCase() ?? '';
  const matches = term
    ? options.filter(({ value, label }) =>
        [value, label].some((text) => text?.toLocaleLowerCase().includes(term)),
      )
    : options;
  const activeIndex = matches.findIndex(({ value }) => value === activeValue);
  const expanded = Boolean(enabled && open && popup);
  const optionId = (index: number) => `${id}-${index}`;

  function show() {
    if (!enabled || openState.current) return;
    openState.current = true;
    setOpen(true);
    onOpen?.();
  }

  function close() {
    openState.current = false;
    setOpen(false);
    setQuery(undefined);
    setActiveValue(undefined);
  }

  function choose(next: string) {
    onChange(next);
    close();
  }

  function navigate(event: KeyboardEvent<HTMLInputElement>) {
    onKeyDown?.(event);
    if (event.defaultPrevented || !enabled || event.nativeEvent.isComposing) return;
    const { key } = event;
    if (key === 'Escape' && openState.current) {
      event.preventDefault();
      event.stopPropagation();
      close();
    } else if (key === 'Enter' && expanded && activeIndex >= 0) {
      event.preventDefault();
      choose(matches[activeIndex]!.value);
    } else if (key === 'ArrowDown' || key === 'ArrowUp') {
      event.preventDefault();
      show();
      const next =
        key === 'ArrowDown'
          ? Math.min(activeIndex + 1, matches.length - 1)
          : activeIndex < 0
            ? matches.length - 1
            : Math.max(activeIndex - 1, 0);
      setActiveValue(matches[next]?.value);
    } else if (expanded && activeIndex >= 0 && (key === 'Home' || key === 'End')) {
      event.preventDefault();
      setActiveValue((key === 'Home' ? matches[0] : matches.at(-1))?.value);
    }
  }

  useLayoutEffect(() => {
    const anchor = input.current;
    if (!enabled || !open || !anchor) return;
    const container = anchor.closest('dialog[open]') ?? document.body;
    const viewport = window.visualViewport;
    function position(event?: Event) {
      if (
        !anchor ||
        (event?.target instanceof Node && list.current?.parentElement?.contains(event.target))
      )
        return;
      const rect = anchor.getBoundingClientRect();
      const viewportTop = viewport?.offsetTop ?? 0;
      const viewportLeft = viewport?.offsetLeft ?? 0;
      const viewportBottom = viewportTop + (viewport?.height ?? window.innerHeight);
      const viewportRight = viewportLeft + (viewport?.width ?? window.innerWidth);
      if (rect.bottom <= viewportTop || rect.top >= viewportBottom) {
        setPopup(undefined);
        return;
      }
      const below = viewportBottom - rect.bottom - inset - offset;
      const above = rect.top - viewportTop - inset - offset;
      const flip = below < 180 && above > below;
      const width = Math.min(Math.max(rect.width, 170), viewportRight - viewportLeft - 2 * inset);
      setPopup({
        container,
        style: {
          left: Math.max(viewportLeft + inset, Math.min(rect.left, viewportRight - width - inset)),
          width,
          maxHeight: Math.max(0, Math.min(315, flip ? above : below)),
          ...(flip
            ? { bottom: window.innerHeight - rect.top + offset }
            : { top: rect.bottom + offset }),
        },
      });
    }
    const resize = new ResizeObserver(() => position());
    resize.observe(anchor);
    position();
    window.addEventListener('scroll', position, true);
    window.addEventListener('resize', position);
    viewport?.addEventListener('resize', position);
    viewport?.addEventListener('scroll', position);
    return () => {
      resize.disconnect();
      window.removeEventListener('scroll', position, true);
      window.removeEventListener('resize', position);
      viewport?.removeEventListener('resize', position);
      viewport?.removeEventListener('scroll', position);
    };
  }, [enabled, open]);

  useLayoutEffect(() => {
    const menu = list.current;
    const option = menu?.children.item(activeIndex) as HTMLElement | undefined;
    const scroll = menu?.parentElement;
    if (!expanded || !option || !scroll) return;
    const optionRect = option.getBoundingClientRect();
    const scrollRect = scroll.getBoundingClientRect();
    if (optionRect.top < scrollRect.top) scroll.scrollTop += optionRect.top - scrollRect.top;
    if (optionRect.bottom > scrollRect.bottom)
      scroll.scrollTop += optionRect.bottom - scrollRect.bottom;
  }, [activeIndex, expanded]);

  return (
    <>
      <span className="editable-combobox">
        <input
          {...inputProps}
          ref={input}
          role="combobox"
          aria-autocomplete="list"
          aria-expanded={expanded}
          aria-controls={expanded ? id : undefined}
          aria-activedescendant={expanded && activeIndex >= 0 ? optionId(activeIndex) : undefined}
          autoComplete="off"
          disabled={disabled}
          readOnly={readOnly}
          value={value}
          onFocus={(event) => {
            onFocus?.(event);
            show();
          }}
          onClick={(event) => {
            onClick?.(event);
            show();
          }}
          onBlur={(event) => {
            onBlur?.(event);
            close();
          }}
          onChange={(event) => {
            const next = event.target.value;
            setQuery(next);
            setActiveValue(undefined);
            onChange(next);
            show();
          }}
          onKeyDown={navigate}
        />
        <ChevronDown
          className="editable-combobox-chevron"
          size={16}
          aria-hidden="true"
          data-open={expanded || undefined}
        />
      </span>
      {expanded &&
        popup &&
        createPortal(
          <div className="editable-combobox-popup" style={popup.style}>
            <ul id={id} ref={list} role="listbox" aria-label="建议选项">
              {matches.map((option, index) => (
                <li
                  key={option.value}
                  id={optionId(index)}
                  role="option"
                  aria-selected={activeIndex >= 0 ? activeIndex === index : option.value === value}
                  data-highlighted={activeIndex === index || undefined}
                  onPointerDown={(event) => event.preventDefault()}
                  onClick={() => choose(option.value)}
                >
                  {option.label ?? option.value}
                </li>
              ))}
            </ul>
            {!matches.length && (
              <div className="editable-combobox-empty" role="status">
                {emptyLabel}
              </div>
            )}
          </div>,
          popup.container,
        )}
    </>
  );
}
