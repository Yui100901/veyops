import { Injectable, NotFoundException } from '@nestjs/common';
import type { Selectable } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { ArtifactsTable } from '../../core/database/schema';
import { type BuildRecipe, recipeFromBuild } from './build-source';
import type { TaskPayload } from '../tasks/tasks.types';
import type { ArtifactPhysical } from '../artifacts/artifact-physical.service';

@Injectable()
export class RebuildOrigins {
  constructor(private readonly store: DatabaseService) {}
  async get(project: string, id: string) {
    const db = this.store.db;
    const row = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('id', '=', id)
      .where('project_id', '=', project)
      .where('artifact_type', '=', 'DOCKER_IMAGE')
      .executeTakeFirst();
    if (!row) throw new NotFoundException('此项目中没有该镜像产物实例');
    const recipe: BuildRecipe | undefined = row.image_build_recipe
      ? JSON.parse(row.image_build_recipe)
      : await this.legacyRecipe(row);
    const physical: ArtifactPhysical | undefined = row.physical_json
      ? JSON.parse(row.physical_json)
      : undefined;
    const oldImageId =
      row.built_image_id ??
      physical?.imageId ??
      row.archive_image_id ??
      (row.storage_type === 'REGISTRY_IMAGE' ? undefined : (row.image_digest ?? undefined));
    return { row, recipe, physical, oldImageId };
  }
  private async legacyRecipe(row: Selectable<ArtifactsTable>) {
    if (!row.pipeline_run_id) return;
    const db = this.store.db;
    const task = await db
      .selectFrom('pipeline_runs as run')
      .innerJoin('tasks as task', 'task.id', 'run.task_id')
      .select(['task.payload_json', 'task.task_type'])
      .where('run.id', '=', row.pipeline_run_id)
      .where('run.project_id', '=', row.project_id)
      .executeTakeFirst();
    if (!task) return;
    const payload = JSON.parse(task.payload_json) as TaskPayload;
    const s = payload.pipeline;
    if (!s || s.projectId !== row.project_id) return;
    if (payload.simplifiedAction) {
      const action = payload.simplifiedAction;
      const image = action.plan.finish.images?.find((i) => i.name === row.artifact_name);
      if (image?.source !== 'BUILT_IN' || !image.buildNodeId || !row.graph_run_id) return;
      const build = await db
        .selectFrom('execution_node_runs as node')
        .innerJoin('tasks as task', 'task.id', 'node.task_id')
        .select('task.payload_json')
        .where('node.run_id', '=', row.graph_run_id)
        .where('node.node_id', '=', image.buildNodeId)
        .executeTakeFirst();
      const node = build && (JSON.parse(build.payload_json) as TaskPayload).simplifiedAction?.node;
      if (node?.type !== 'BUILD' || !node.build?.dockerfilePath) return;
      return recipeFromBuild(s, {
        contextPath: node.build.repoPath || '.',
        dockerfile: node.build.dockerfilePath,
      });
    }
    if (task.task_type !== 'PIPELINE' || s.mode === 'DEPLOY_ARTIFACT') return;
    const declared = s.definition.artifacts?.find((a) => a.name === row.artifact_name);
    if (declared?.imageReference || (!declared && s.definition.artifactType !== 'DOCKER_IMAGE'))
      return;
    return recipeFromBuild(s, {
      contextPath: s.definition.repoPath || '.',
      dockerfile: s.definition.dockerfilePath,
    });
  }
  private results(project: string) {
    return this.store.db
      .selectFrom('artifacts')
      .select([
        'id',
        'pipeline_run_id as runId',
        'storage_key as reference',
        'built_image_id as imageId',
        'source_commit as commitSha',
        'created_at as createdAt',
      ])
      .where('project_id', '=', project)
      .orderBy('created_at', 'desc')
      .limit(50);
  }
  fromServerImage(project: string, server: string, image: string) {
    return this.results(project)
      .where('rebuilt_from_server_id', '=', server)
      .where('rebuilt_from_image_id', '=', image)
      .execute();
  }
  async history(project: string, id: string) {
    const { row, recipe, oldImageId, physical } = await this.get(project, id);
    const results = await this.results(project)
      .where('rebuilt_from_artifact_id', '=', id)
      .execute();
    return {
      artifactId: id,
      oldImageId,
      reference: row.storage_key,
      registryDigest:
        row.storage_type === 'REGISTRY_IMAGE' ? row.image_digest : physical?.publishedImage?.digest,
      repoDigests: physical?.repoDigests,
      platform: row.built_image_platform ?? physical?.platform,
      serverId: row.server_id,
      runId: row.pipeline_run_id,
      recipe,
      parent: {
        artifactId: row.rebuilt_from_artifact_id,
        imageId: row.rebuilt_from_image_id,
        serverId: row.rebuilt_from_server_id,
      },
      results,
    };
  }
}
