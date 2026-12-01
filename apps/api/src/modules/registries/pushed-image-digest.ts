export function pushedImageDigest(output: string, tag: string) {
  const digests = output.split(/\r?\n/).flatMap((line) => {
    if (!line.startsWith(`${tag}: `)) return [];
    const match = /^digest: (sha256:[a-f0-9]{64})\s+size: [0-9]+\s*$/.exec(
      line.slice(tag.length + 2),
    );
    return match ? [match[1]] : [];
  });
  if (digests.length !== 1) throw new Error('Registry推送未返回本次标签的唯一镜像Digest');
  return digests[0]!;
}
