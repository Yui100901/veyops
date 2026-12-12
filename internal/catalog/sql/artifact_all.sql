select kind, id, min(name) as name, min(identifier) as identifier, "projectId", "projectName",
          min(priority) as priority, cast(null as text) as image_context from (select cast('ARTIFACT_VERSION' as text) as kind, coalesce(r.logical_artifact_id, r.id) as id, coalesce(d.name, r.artifact_name, r.artifact_type) as name,
        coalesce(r.image_tag, r.source_commit, r.logical_artifact_id, r.id) as identifier, p.id as "projectId",
        p.name as "projectName",
        case when lower(coalesce(r.logical_artifact_id, r.id)) = @term or lower(coalesce(r.image_tag, r.source_commit, r.logical_artifact_id, r.id)) = @term or lower(r.id) = @term or lower(r.source_commit) = @term or lower(r.image_digest) = @term or lower(r.archive_image_id) = @term or lower(r.image_repository || ':' || r.image_tag) = @term then 0
          when lower(coalesce(r.logical_artifact_id, r.id)) like @prefix escape '!' or lower(coalesce(r.image_tag, r.source_commit, r.logical_artifact_id, r.id)) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from artifacts r join visible_projects p on p.id = r.project_id
          left join project_artifact_definitions d on d.id = r.artifact_definition_id
          where r.temporary_root_id is null and r.lifecycle_state = 'ACTIVE' and r.pruned_at is null and (lower(coalesce(r.logical_artifact_id, r.id)) like @contains escape '!' or lower(coalesce(r.image_tag, r.source_commit, r.logical_artifact_id, r.id)) like @contains escape '!' or lower(r.id) like @contains escape '!' or lower(r.source_commit) like @contains escape '!' or lower(r.image_digest) like @contains escape '!' or lower(r.archive_image_id) like @contains escape '!' or lower(r.image_repository || ':' || r.image_tag) like @contains escape '!' or exists (select 1 from artifact_sources s where s.artifact_id = r.id
          and lower(s.commit_sha) like @contains escape '!'))) copies group by kind, id, "projectId", "projectName"
