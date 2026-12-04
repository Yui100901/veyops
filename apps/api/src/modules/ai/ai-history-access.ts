import type { AiPolicy } from './ai-policy.service';
import type { AiContextDto } from './ai.dto';
import type { CurrentUser } from '../auth/auth.decorators';

export interface AiHistoryAccess {
  key: string;
  role: CurrentUser['role'];
  policies: AiPolicy[];
}

interface StoredMessage {
  role: string;
  content_json: string;
}

// These tools were constrained to the immutable selection on the old command page.
const legacyCommandTools = new Set(['inspect_servers', 'execute_command', 'initialize_component']);

export function readableHistory<T extends StoredMessage>(
  messages: T[],
  access: AiHistoryAccess,
  context?: AiContextDto,
  projectId?: string,
) {
  const unrestricted = access.policies.every(
    (scope) =>
      !scope.projectIds &&
      !scope.serverIds &&
      !scope.repositoryIds &&
      !scope.allowedActions &&
      !scope.deniedActions?.length &&
      !scope.actionRules?.length,
  );
  const targets = context?.kind === 'COMMAND_TARGETS' ? context.serverIds : undefined;
  const scopes = access.policies.filter((p) => !p.projectId || p.projectId === projectId);
  const targetsAllowed =
    !!targets?.length &&
    scopes.every(
      (p) =>
        (!projectId || !p.projectIds || p.projectIds.includes(projectId)) &&
        targets.every((id) => !p.serverIds || p.serverIds.includes(id)),
    );
  // Unmarked answers can quote any preceding tool. Only restore the legacy prefix when
  // today's owner can read all its sources. Old rows did not record the owner's former role.
  let legacyReadable = access.role === 'ADMIN' && (unrestricted || targetsAllowed);
  return new Set(
    messages.filter((message) => {
      if (message.role === 'USER') return true;
      const data = JSON.parse(message.content_json) as { accessKey?: string; name?: string };
      if (Object.hasOwn(data, 'accessKey')) {
        legacyReadable = false;
        return data.accessKey === access.key;
      }
      if (!unrestricted && message.role === 'TOOL') {
        const name = data.name;
        legacyReadable =
          legacyReadable &&
          !!name &&
          legacyCommandTools.has(name) &&
          scopes.every(
            (p) =>
              !p.deniedActions?.includes(name) &&
              (!p.allowedActions || p.allowedActions.includes(name)) &&
              !p.actionRules?.some((rule) => rule.action === name && rule.effect === 'DENY'),
          );
      }
      return legacyReadable && (message.role === 'ASSISTANT' || message.role === 'TOOL');
    }),
  );
}
