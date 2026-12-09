import { ConflictException, Injectable } from '@nestjs/common';
import { mkdir, mkdtemp, realpath, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { dataDirectory } from '../../core/config';
import { prepareBuild } from '../../infrastructure/docker/prepare-build';
import { ArtifactsService } from '../artifacts/artifacts.service';
import { FlowWorkspaceService } from '../execution-graphs/flow-workspace.service';
import { RepositoryMetadataService } from '../projects/repository-metadata.service';
import { normalizeRelativePath } from '../pipelines/pipeline.validation';
import type { RebuildPlan } from './image-rebuild.types';

@Injectable()
export class RebuildContext {
  constructor(
    private readonly artifacts: ArtifactsService,
    private readonly workspaces: FlowWorkspaceService,
    private readonly repositories: RepositoryMetadataService,
  ) {}
  async use<T>(
    plan: Pick<RebuildPlan, 'projectId' | 'projectSlug' | 'recipe' | 'workspace' | 'checkouts'>,
    signal: AbortSignal,
    work: (context: Awaited<ReturnType<typeof prepareBuild>>) => Promise<T>,
  ) {
    const base = join(dataDirectory, 'builds');
    await mkdir(base, { recursive: true, mode: 0o700 });
    const tmp = await mkdtemp(join(await realpath(base), 'image-rebuild-'));
    const ctx = { signal };
    try {
      let root = join(tmp, 'source');
      const retained = plan.workspace;
      const workspace = retained
        ? await this.workspaces.open(
            randomUUID(),
            { location: 'MANAGER', projectSlug: plan.projectSlug },
            signal,
          )
        : undefined;
      try {
        if (retained && workspace) {
          await this.workspaces.restore(workspace, retained.fingerprint, ctx, (archive) =>
            this.artifacts.stageHistoricalWorkspace(plan.projectId, retained, archive, signal),
          );
          root = workspace.path;
        } else {
          await mkdir(root, { mode: 0o700 });
          for (const { path, pin } of plan.checkouts) {
            signal.throwIfAborted();
            const directory = join(root, normalizeRelativePath(path));
            if (directory !== root)
              await mkdir(join(directory, '..'), { recursive: true, mode: 0o700 });
            await this.repositories.checkoutGraphSource(plan.projectId, pin, signal, directory);
            // Fresh Git sources are the committed tree. Never send transient .git credentials or fetch metadata.
            await rm(join(directory, '.git'), { recursive: true, force: true });
          }
        }
        const prepared = await prepareBuild(
          join(root, normalizeRelativePath(plan.recipe.contextPath)),
          plan.recipe.dockerfile,
          join(tmp, 'context.tar'),
          signal,
        ).catch((error: unknown) => {
          signal.throwIfAborted();
          if (error instanceof Error && 'code' in error)
            throw new ConflictException(
              '读取构建上下文或 Dockerfile 失败，请核对相对目录、文件和权限',
            );
          throw new ConflictException(error instanceof Error ? error.message : '构建上下文不可用');
        });
        return await work(prepared);
      } finally {
        if (workspace) await this.workspaces.cleanup(workspace);
      }
    } finally {
      await rm(tmp, { recursive: true, force: true });
    }
  }
}
