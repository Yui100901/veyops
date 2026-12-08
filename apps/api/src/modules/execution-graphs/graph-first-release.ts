import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsObject,
  IsOptional,
  IsString,
  IsUUID,
  MaxLength,
  ValidateNested,
} from 'class-validator';
import { ExpectedGraphRevisionDto, type GraphDefinition } from './execution-graph-definition';
import { templateArtifactBindings } from './graph-flow-templates';
import { SimplifiedGitRef } from './simplified-flow-definition';

export class FirstReleaseDto extends ExpectedGraphRevisionDto {
  @IsOptional() @IsUUID() repositoryId?: string;
  @IsOptional() @IsObject() @ValidateNested() @Type(() => SimplifiedGitRef) ref?: SimplifiedGitRef;
  @IsOptional() @IsUUID() serviceId?: string;
  @IsOptional() @IsUUID() artifactDefinitionId?: string;
  @IsOptional() @IsBoolean() wholeWorkspace?: boolean;
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  serverIds?: string[];
  @IsOptional() @IsString() @MaxLength(65536) buildCommand?: string;
  @IsOptional() @IsString() @MaxLength(65536) deployCommand?: string;
  @IsOptional() @IsString() @MaxLength(300) dockerfilePath?: string;
}

/** Identify the three paired template paths in the compiled draft, independent of labels and layout. */
export function firstReleaseRoles({ canvas, flows }: GraphDefinition) {
  if (canvas?.model !== 'FLOW_V2' || flows.length !== 3) return;
  const buildOnly = flows.find(
    ({ nodes }) => nodes.some((n) => n.type === 'BUILD') && !nodes.some((n) => n.type === 'SHELL'),
  );
  const deployOnly = flows.find(
    ({ nodes }) => nodes.some((n) => n.type === 'SHELL') && !nodes.some((n) => n.type === 'BUILD'),
  );
  const delivery = flows.find((flow) => flow !== buildOnly && flow !== deployOnly);
  const build = buildOnly?.nodes.find((n) => n.type === 'BUILD');
  const deployStart = deployOnly?.nodes.find((n) => n.type === 'START');
  const deploy = deployOnly?.nodes.find((n) =>
    deployOnly.edges.some((edge) => edge.from === deployStart?.id && edge.to === n.id),
  );
  const buildEnd = buildOnly?.nodes.find((n) => n.type === 'END');
  const deliveryEnd = delivery?.nodes.find((n) => n.type === 'END');
  if (
    !buildOnly ||
    !deployOnly ||
    !delivery ||
    !build ||
    deploy?.type !== 'SHELL' ||
    !buildEnd ||
    !deliveryEnd ||
    !delivery.nodes.some((n) => n.id === build.id) ||
    !delivery.nodes.some((n) => n.id === deploy.id)
  )
    return;
  if (
    canvas.nodes.some(
      (n) =>
        n.start?.sources?.some((s) => s.repositoryId || s.ref) ||
        n.start?.execution ||
        n.start?.release ||
        n.start?.artifacts?.length ||
        n.finish?.artifacts?.length ||
        n.build?.buildCommand ||
        n.build?.installCommand ||
        n.shell?.command,
    )
  )
    return;
  return {
    buildOnly: buildOnly.id,
    deployOnly: deployOnly.id,
    delivery: delivery.id,
    build: build.id,
    deploy: deploy.id,
    buildEnd: buildEnd.id,
    deliveryEnd: deliveryEnd.id,
  };
}

export function applyFirstRelease(
  canvas: NonNullable<GraphDefinition['canvas']>,
  roles: NonNullable<ReturnType<typeof firstReleaseRoles>>,
  input: FirstReleaseDto,
  artifact?: { id: string; kind: string },
) {
  const image = artifact?.kind === 'DOCKER_IMAGE';
  const { current, historical, registered } = templateArtifactBindings(
    artifact?.id,
    image && Boolean(input.dockerfilePath),
    roles.build,
  );
  for (const node of canvas.nodes) {
    if (
      node.type === 'START' &&
      [roles.delivery, roles.buildOnly, roles.deployOnly].includes(node.id)
    ) {
      const start = (node.start ??= {});
      if (node.id === roles.buildOnly) start.workspaceRebuild = true;
      if (input.serverIds !== undefined) start.execution = { serverIds: input.serverIds };
      if (node.id !== roles.deployOnly && input.repositoryId)
        start.sources = [
          {
            id: start.sources?.[0]?.id ?? 'source',
            repositoryId: input.repositoryId,
            ref: input.ref,
          },
        ];
      if (node.id !== roles.buildOnly) {
        if (input.serviceId) start.release = { serviceId: input.serviceId };
        start.artifacts = node.id === roles.delivery ? current : historical;
      }
    } else if (node.id === roles.buildEnd || node.id === roles.deliveryEnd) {
      node.finish = { ...node.finish, artifacts: registered };
    } else if (node.id === roles.build) {
      node.build = {
        ...node.build,
        buildCommand: input.buildCommand,
        dockerfilePath: image ? input.dockerfilePath : undefined,
      };
    } else if (node.id === roles.deploy) {
      node.shell = { ...node.shell, command: input.deployCommand };
    }
  }
  return canvas;
}
