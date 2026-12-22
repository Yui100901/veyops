import { useId, useRef, useState } from 'react';
import type { ComponentProps } from 'react';
import * as Dropdown from '@radix-ui/react-dropdown-menu';
import { Check, ChevronDown, ChevronRight, Minus, Server as ServerIcon } from 'lucide-react';
import { post, refreshResourceLists, useResource } from '../../api';
import { ResourceCreateLink, useResourceRole } from '../../ResourceCreateLink';
import { ErrorBanner } from '../../components';
import type { Server, ServerGroup } from '../../models';
import type { TargetSelection } from './BatchTargets';
import './server-target-picker.css';

export function useBatchTargetResources(enabled = true) {
  const servers = useResource<Server[]>(enabled ? '/servers' : null);
  const groups = useResource<ServerGroup[]>(enabled ? '/server-groups' : null);
  return { servers, groups };
}

export function ServerTargetCreateLinks({ menu = false }: { menu?: boolean }) {
  const role = useResourceRole();
  if (role !== 'ADMIN') return null;
  const server = (
    <ResourceCreateLink
      href="#/servers?new=server"
      adminOnly
      onReturn={() => refreshResourceLists('/servers')}
    >
      接入服务器
    </ResourceCreateLink>
  );
  const group = (
    <ResourceCreateLink
      href="#/servers?new=group"
      adminOnly
      onReturn={() => refreshResourceLists('/servers', '/server-groups')}
    >
      新建分组
    </ResourceCreateLink>
  );
  if (menu)
    return (
      <div className="server-target-create-actions">
        <Dropdown.Item asChild>{server}</Dropdown.Item>
        <Dropdown.Item asChild>{group}</Dropdown.Item>
      </div>
    );
  return (
    <>
      {server}
      {group}
    </>
  );
}

export function resolveSelectedServerIds(selection: TargetSelection, groups: ServerGroup[]) {
  const ids = new Set(selection.serverIds);
  const selectedGroups = new Set(selection.groupIds);
  for (const group of groups) {
    if (selectedGroups.has(group.id)) for (const id of group.serverIds) ids.add(id);
  }
  return ids;
}

export function organizeServers(servers: readonly Server[], groups: readonly ServerGroup[]) {
  const byId = new Map(servers.map((server) => [server.id, server]));
  const sections = groups.map((group) => ({
    ...group,
    members: group.serverIds.flatMap((id) => {
      const member = byId.get(id);
      return member ? [member] : [];
    }),
  }));
  const groupedIds = new Set(sections.flatMap(({ serverIds }) => serverIds));
  return { byId, sections, ungrouped: servers.filter(({ id }) => !groupedIds.has(id)) };
}

export function ServerSelect({
  servers,
  groups,
  groupValue,
  emptyText = '选择服务器',
  unavailableText = '已关联服务器不可用',
  ...props
}: Omit<ComponentProps<'select'>, 'children'> & {
  servers: readonly Server[];
  groups: readonly ServerGroup[];
  groupValue?: (group: ServerGroup) => string | undefined;
  emptyText?: string;
  unavailableText?: string;
}) {
  const { sections, ungrouped, byId } = organizeServers(servers, groups);
  const value = String(props.value ?? props.defaultValue ?? '');
  const optionsByGroup = sections.map((group) => ({ ...group, targetValue: groupValue?.(group) }));
  const available =
    byId.has(value) || optionsByGroup.some(({ targetValue }) => targetValue === value);
  const options = (members: readonly Server[]) =>
    members.map(({ id, name, host }) => (
      <option key={id} value={id}>
        {name} · {host}
      </option>
    ));
  return (
    <select {...props}>
      <option value="">{emptyText}</option>
      {value && !available && <option value={value}>{unavailableText}</option>}
      {optionsByGroup
        .filter(({ members, targetValue }) => members.length > 0 || targetValue)
        .map(({ id, name, members, targetValue }) => (
          <optgroup key={id} label={name}>
            {targetValue && <option value={targetValue}>{name}（整组）</option>}
            {options(members)}
          </optgroup>
        ))}
      {ungrouped.length > 0 && <optgroup label="未分组">{options(ungrouped)}</optgroup>}
    </select>
  );
}

function TargetMenuItem({
  name,
  hint,
  checked,
  disabled,
  onToggle,
}: {
  name: string;
  hint?: string;
  checked: boolean | 'indeterminate';
  disabled?: boolean;
  onToggle: () => void;
}) {
  return (
    <Dropdown.CheckboxItem
      className="server-target-option"
      checked={checked}
      disabled={disabled}
      onSelect={(event) => event.preventDefault()}
      onCheckedChange={onToggle}
      textValue={name}
    >
      <span className="server-target-check" aria-hidden="true">
        <Dropdown.ItemIndicator>
          {checked === 'indeterminate' ? <Minus size={12} /> : <Check size={12} />}
        </Dropdown.ItemIndicator>
      </span>
      <span>{name}</span>
      {hint && <small>{hint}</small>}
    </Dropdown.CheckboxItem>
  );
}

export function GroupedTargetPicker({
  servers,
  groups,
  selection,
  onChange,
  label = '服务器',
  disabled,
  fixedServers = false,
  maxServers,
  showCreateActions = true,
}: {
  servers: readonly Server[];
  groups: ServerGroup[];
  selection: TargetSelection;
  onChange: (selection: TargetSelection) => void;
  label?: string;
  disabled?: boolean;
  fixedServers?: boolean;
  maxServers?: number;
  showCreateActions?: boolean;
}) {
  const [query, setQuery] = useState('');
  const [review, setReview] = useState<ServerGroup>();
  const [resolving, setResolving] = useState(false);
  const [reviewError, setReviewError] = useState('');
  const attempt = useRef(0);
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(() => new Set());
  const pickerId = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  // A native modal makes body-level portals inert. Keep the menu in its dialog.
  const [menuHost, setMenuHost] = useState<HTMLDialogElement | null>(null);
  const { byId, sections, ungrouped } = organizeServers(servers, groups);
  const selected = resolveSelectedServerIds(selection, groups);
  const explicitGroups = new Set(selection.groupIds);
  const knownGroups = new Set(groups.map(({ id }) => id));
  const unavailable = [...selected].filter((id) => !byId.has(id));
  const unavailableGroups = [...explicitGroups].filter((id) => !knownGroups.has(id));
  const term = query.trim().toLocaleLowerCase();
  const matches = (value: string) => value.toLocaleLowerCase().includes(term);
  const matchingServer = ({ name, host, tags }: Server) =>
    matches([name, host, ...(tags ?? [])].join(' '));
  const matchingSections = sections
    .map((group) => ({
      group,
      visible: matches(group.name) ? group.members : group.members.filter(matchingServer),
    }))
    .filter(({ group, visible }) => matches(group.name) || visible.length);
  const matchingUngrouped = ungrouped.filter(matchingServer);
  const matchingUnavailable = unavailable.filter((id) => matches('不可用服务器 ' + id));
  const matchingUnavailableGroups = unavailableGroups.filter((id) => matches('不可用分组 ' + id));

  function exceedsLimit(ids: readonly string[]) {
    return maxServers !== undefined && new Set([...selected, ...ids]).size > maxServers;
  }

  function toggle(ids: string[], checked: boolean, groupId?: string) {
    if (checked && exceedsLimit(ids)) return;
    const nextServers = new Set(selected);
    const nextGroups = new Set(explicitGroups);
    if (groupId) {
      if (checked) nextGroups.add(groupId);
      else nextGroups.delete(groupId);
    }
    for (const id of ids) {
      if (checked) nextServers.add(id);
      else nextServers.delete(id);
    }
    // Removing a member breaks explicitly selected overlapping groups as well.
    for (const group of groups)
      if (group.serverIds.some((id) => !nextServers.has(id))) nextGroups.delete(group.id);
    const groupIds = fixedServers ? [] : [...nextGroups];
    const covered = resolveSelectedServerIds({ groupIds }, groups);
    onChange({
      ...selection,
      serverIds: [...nextServers].filter((id) => !covered.has(id)),
      groupIds,
    });
  }

  function endReview() {
    attempt.current++;
    setResolving(false);
    setReviewError('');
    setReview(undefined);
  }

  async function confirmFixedGroup(group: ServerGroup) {
    const sequence = ++attempt.current;
    setResolving(true);
    setReviewError('');
    try {
      const resolved = await post<ServerGroup>(`/server-groups/${group.id}/resolve`, {
        expectedMemberRevision: group.memberRevision,
      });
      if (sequence !== attempt.current) return;
      if (
        resolved.id !== group.id ||
        resolved.serverIds.length !== group.serverIds.length ||
        resolved.serverIds.some((id, i) => id !== group.serverIds[i] || !byId.has(id)) ||
        exceedsLimit(resolved.serverIds)
      ) {
        throw new Error('目标已变更，请刷新后重新选择。');
      }
      toggle(resolved.serverIds, true);
      endReview();
    } catch (error) {
      if (sequence === attempt.current) {
        setReviewError(error instanceof Error ? error.message : '无法核对分组，请刷新后重试。');
        setResolving(false);
      }
    }
  }

  function toggleGroupVisibility(groupId: string) {
    setCollapsedGroups((previous) => {
      const next = new Set(previous);
      if (next.has(groupId)) next.delete(groupId);
      else next.add(groupId);
      return next;
    });
  }

  function serverRows(members: readonly Server[]) {
    return members.map(({ id, name, host }) => (
      <TargetMenuItem
        key={id}
        name={name}
        hint={host}
        checked={selected.has(id)}
        disabled={!selected.has(id) && exceedsLimit([id])}
        onToggle={() => toggle([id], !selected.has(id))}
      />
    ));
  }

  const empty =
    !matchingSections.length &&
    !matchingUngrouped.length &&
    !matchingUnavailable.length &&
    !matchingUnavailableGroups.length;
  return (
    <Dropdown.Root
      modal={false}
      onOpenChange={(open) => {
        setQuery('');
        if (!open) endReview();
        if (open) setMenuHost(trigger.current?.closest('dialog') ?? null);
      }}
    >
      <Dropdown.Trigger asChild>
        <button
          type="button"
          ref={trigger}
          className="button secondary server-target-trigger"
          disabled={disabled}
        >
          <ServerIcon size={15} aria-hidden="true" />
          <span>{label}</span>
          <small>{selected.size ? `已选 ${selected.size} 台` : '请选择'}</small>
          <ChevronDown size={14} aria-hidden="true" />
        </button>
      </Dropdown.Trigger>
      <Dropdown.Portal container={menuHost}>
        <Dropdown.Content
          className="server-target-popup"
          align="start"
          sideOffset={5}
          collisionPadding={8}
        >
          {review ? (
            <div className="server-target-review">
              <strong>
                固定「{review.name}」全部 {review.serverIds.length} 台服务器
              </strong>
              <p>将保存下列主机。后续分组变化不会更改这份名单。</p>
              <ol>
                {review.serverIds.map((id) => (
                  <li key={id}>
                    {byId.get(id)?.name ?? '不可用服务器'} · {byId.get(id)?.host}
                  </li>
                ))}
              </ol>
              {reviewError && <p role="alert">{reviewError}</p>}
              <Dropdown.Item
                disabled={resolving}
                className="server-target-option"
                onSelect={(event) => {
                  event.preventDefault();
                  void confirmFixedGroup(review);
                }}
              >
                {resolving ? '正在核对…' : '确认固定完整名单'}
              </Dropdown.Item>
              <Dropdown.Item
                className="server-target-option"
                onSelect={(event) => {
                  event.preventDefault();
                  endReview();
                }}
              >
                取消
              </Dropdown.Item>
            </div>
          ) : (
            <>
              {servers.length + groups.length > 6 && (
                <div className="server-target-search">
                  <input
                    type="search"
                    aria-label="搜索服务器与分组"
                    placeholder="搜索服务器与分组"
                    value={query}
                    onChange={(event) => setQuery(event.target.value)}
                    onKeyDown={(event) => {
                      if (!['Escape', 'Tab'].includes(event.key)) event.stopPropagation();
                      if (event.key === 'Enter') event.preventDefault();
                    }}
                  />
                </div>
              )}
              <div className="server-target-options">
                {matchingSections.map(({ group, visible }) => {
                  const ids = group.serverIds;
                  const incomplete = group.members.length !== ids.length;
                  const selectedCount = ids.filter((id) => selected.has(id)).length;
                  const checked =
                    explicitGroups.has(group.id) ||
                    (ids.length > 0 && ids.length === selectedCount);
                  const expanded = !!term || !collapsedGroups.has(group.id);
                  const membersId = pickerId + '-' + group.id;
                  const disclosureLabel = (expanded ? '收起' : '展开') + '分组 ' + group.name;
                  return (
                    <Dropdown.Group
                      key={group.id}
                      className="server-target-section"
                      aria-label={group.name}
                    >
                      <div className="server-target-group-heading">
                        <TargetMenuItem
                          name={group.name}
                          hint={incomplete ? '成员不可用' : `${ids.length} 台`}
                          checked={checked || (selectedCount > 0 ? 'indeterminate' : false)}
                          disabled={!checked && (incomplete || !ids.length || exceedsLimit(ids))}
                          onToggle={() => {
                            if (fixedServers && !checked) setReview(group);
                            else toggle(ids, !checked, group.id);
                          }}
                        />
                        {visible.length > 0 && (
                          <Dropdown.Item
                            className="server-target-group-toggle"
                            aria-label={disclosureLabel}
                            aria-controls={membersId}
                            aria-expanded={expanded}
                            title={term ? '搜索时显示匹配的组内服务器' : disclosureLabel}
                            disabled={!!term}
                            onSelect={(event) => {
                              event.preventDefault();
                              toggleGroupVisibility(group.id);
                            }}
                          >
                            {expanded ? (
                              <ChevronDown size={15} aria-hidden="true" />
                            ) : (
                              <ChevronRight size={15} aria-hidden="true" />
                            )}
                          </Dropdown.Item>
                        )}
                      </div>
                      {visible.length > 0 && (
                        <div
                          id={membersId}
                          className="server-target-group-members"
                          hidden={!expanded}
                        >
                          {expanded && serverRows(visible)}
                        </div>
                      )}
                    </Dropdown.Group>
                  );
                })}
                {!!matchingUngrouped.length && (
                  <Dropdown.Group className="server-target-section" aria-label="未分组">
                    <Dropdown.Label className="server-target-list-label">未分组</Dropdown.Label>
                    {serverRows(matchingUngrouped)}
                  </Dropdown.Group>
                )}
                {(matchingUnavailable.length > 0 || matchingUnavailableGroups.length > 0) && (
                  <Dropdown.Group className="server-target-section" aria-label="不可用目标">
                    {matchingUnavailableGroups.length > 0 && (
                      <p className="field-note">
                        分组已失效或含非服务器节点。请移除旧选择，或前往{' '}
                        <a
                          href={`#/nodes?groupId=${encodeURIComponent(matchingUnavailableGroups[0])}`}
                        >
                          节点管理
                        </a>{' '}
                        核对完整名单。
                      </p>
                    )}
                    <Dropdown.Label className="server-target-list-label">不可用目标</Dropdown.Label>
                    {matchingUnavailableGroups.map((id) => (
                      <TargetMenuItem
                        key={id}
                        name={`分组 ${id.slice(0, 8)}`}
                        checked
                        onToggle={() => toggle([], false, id)}
                      />
                    ))}
                    {matchingUnavailable.map((id) => (
                      <TargetMenuItem
                        key={id}
                        name={`服务器 ${id.slice(0, 8)}`}
                        checked
                        onToggle={() => toggle([id], false)}
                      />
                    ))}
                  </Dropdown.Group>
                )}
                {empty && (
                  <Dropdown.Label className="server-target-list-label">
                    {term ? '没有匹配的目标' : '暂无可选服务器'}
                  </Dropdown.Label>
                )}
              </div>
              {showCreateActions && <ServerTargetCreateLinks menu />}
            </>
          )}
        </Dropdown.Content>
      </Dropdown.Portal>
    </Dropdown.Root>
  );
}

export function BatchTargetPicker({
  resources,
  ...props
}: Omit<ComponentProps<typeof GroupedTargetPicker>, 'servers' | 'groups'> & {
  resources?: ReturnType<typeof useBatchTargetResources>;
}) {
  const fetched = useBatchTargetResources(!resources);
  const { servers, groups } = resources ?? fetched;
  return (
    <div className="server-target-picker">
      <GroupedTargetPicker
        {...props}
        label={servers.loading || groups.loading ? '读取服务器…' : props.label}
        disabled={props.disabled || servers.loading || groups.loading}
        servers={servers.data ?? []}
        groups={groups.data ?? []}
      />
      <ErrorBanner error={servers.error} retry={servers.reload} />
      <ErrorBanner error={groups.error} retry={groups.reload} />
    </div>
  );
}
