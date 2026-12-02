import { Sparkles } from 'lucide-react';
import type { User } from '../../models';
import { AIPage } from '../ai/AI';
import type { TargetSelection } from './BatchTargets';

export function TargetedOperationsAI({ user, serverIds }: { user: User; serverIds: string[] }) {
  return <AIPage user={user} context={{ kind: 'COMMAND_TARGETS', serverIds }} />;
}

export function TargetedOperationsAILink({
  selection,
  disabled,
}: {
  selection: TargetSelection;
  disabled?: boolean;
}) {
  const query = new URLSearchParams();
  selection.serverIds?.forEach((id) => query.append('serverId', id));
  selection.groupIds?.forEach((id) => query.append('groupId', id));
  const label = (
    <>
      <Sparkles size={16} aria-hidden="true" /> AI 运维助手
    </>
  );
  return (
    <div>
      {disabled ? (
        <button className="button secondary" type="button" disabled>
          {label}
        </button>
      ) : (
        <a className="button secondary" href={'#/operations/ai' + (query.size ? `?${query}` : '')}>
          {label}
        </a>
      )}
    </div>
  );
}
