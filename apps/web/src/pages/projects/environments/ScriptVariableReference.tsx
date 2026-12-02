import { useState, type ReactNode } from 'react';
import type { Project } from '../../../models';
import './script-variable-reference.css';

export interface ScriptVariableRow {
  name: string;
  source: string;
  value?: string;
  detail?: string;
}

export function projectScriptVariables(project: Pick<Project, 'id' | 'slug'>): ScriptVariableRow[] {
  return [
    { name: 'VEYOPS_PROJECT_SLUG', value: project.slug, source: '项目标识' },
    { name: 'VEYOPS_PROJECT_ID', value: project.id, source: '项目 ID' },
  ];
}

export function ScriptVariableReference({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}) {
  const [expanded, setExpanded] = useState(false);
  return (
    <details
      className="script-variable-reference"
      onToggle={(event) => setExpanded(event.currentTarget.open)}
    >
      <summary>{title}</summary>
      {expanded && <div className="script-variable-reference-body">{children}</div>}
    </details>
  );
}

export function ScriptVariableTable({ rows }: { rows: readonly ScriptVariableRow[] }) {
  return (
    <table className="script-variable-table">
      <thead>
        <tr>
          <th scope="col">变量名</th>
          <th scope="col">值</th>
          <th scope="col">来源</th>
        </tr>
      </thead>
      <tbody>
        {rows.map(({ name, value, detail, source }) => (
          <tr key={name}>
            <td>
              <code>{name}</code>
            </td>
            <td>
              {value !== undefined && <code>{value || '""'}</code>}
              {detail && <small>{detail}</small>}
            </td>
            <td>{source}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
