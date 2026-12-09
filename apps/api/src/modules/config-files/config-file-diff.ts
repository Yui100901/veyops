interface DiffLine {
  kind: 'context' | 'remove' | 'add';
  oldLine: number | null;
  newLine: number | null;
  text: string;
}

const maxCells = 150_000;
const maxLines = 80;
const maxColumns = 320;
const contextLines = 2;

function fileLines(text: string): string[] {
  return text.match(/[^\n]*\n|[^\n]+$/g) ?? [];
}

export function configFileDiff(previous: string, reference: string) {
  const result = { lines: [] as DiffLine[], truncated: false };
  if (previous === reference) return result;
  const old = fileLines(previous);
  const next = fileLines(reference);
  let start = 0;
  let endOld = old.length;
  let endNew = next.length;
  while (start < endOld && start < endNew && old[start] === next[start]) start++;
  while (endOld > start && endNew > start && old[endOld - 1] === next[endNew - 1]) {
    endOld--;
    endNew--;
  }

  function emit(kind: DiffLine['kind'], left: number | null, right: number | null) {
    const raw = left === null ? next[right!] : old[left];
    let text = raw.endsWith('\n') ? raw.slice(0, -1).replace(/\r$/, '␍') : raw + ' 〔行末无换行〕';
    if (text.length > maxColumns) {
      text = text.slice(0, maxColumns) + '…';
      result.truncated = true;
    }
    result.lines.push({
      kind,
      oldLine: left === null ? null : left + 1,
      newLine: right === null ? null : right + 1,
      text,
    });
  }

  for (let i = Math.max(0, start - contextLines); i < start; i++) emit('context', i, i);
  const height = endOld - start;
  const width = endNew - start;
  let left = start;
  let right = start;
  if (height && width && (height + 1) * (width + 1) > maxCells) {
    // Avoid quadratic work for largely rewritten files. Show both sides of the changed range.
    result.truncated = true;
    const perSide = Math.floor((maxLines - contextLines * 2) / 2);
    for (; left < Math.min(endOld, start + perSide); left++) emit('remove', left, null);
    for (; right < Math.min(endNew, start + perSide); right++) emit('add', null, right);
  } else {
    const stride = width + 1;
    const common = new Uint16Array(height && width ? (height + 1) * stride : 0);
    for (let i = height - 1; i >= 0 && width; i--) {
      for (let j = width - 1; j >= 0; j--) {
        const index = i * stride + j;
        common[index] =
          old[start + i] === next[start + j]
            ? 1 + common[index + stride + 1]
            : Math.max(common[index + 1], common[index + stride]);
      }
    }
    while (left < endOld || right < endNew) {
      if (result.lines.length >= maxLines - contextLines) {
        result.truncated = true;
        break;
      }
      const index = (left - start) * stride + right - start;
      if (left < endOld && right < endNew && old[left] === next[right]) {
        const from = left;
        const offset = right - left;
        while (left < endOld && right < endNew && old[left] === next[right]) {
          left++;
          right++;
        }
        for (let i = from; i < left; i++) {
          if (i >= from + contextLines && i < left - contextLines) continue;
          if (result.lines.length >= maxLines - contextLines) {
            result.truncated = true;
            break;
          }
          emit('context', i, i + offset);
        }
      } else if (
        right === endNew ||
        (left < endOld && common[index + stride] >= common[index + 1])
      ) {
        emit('remove', left++, null);
      } else {
        emit('add', null, right++);
      }
    }
  }
  for (let i = 0; i < Math.min(contextLines, old.length - endOld); i++) {
    emit('context', endOld + i, endNew + i);
  }
  return result;
}
