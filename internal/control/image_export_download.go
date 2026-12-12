package control

import (
	"database/sql"
	"errors"
	"os"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/tasklog"
)

func (q *request) imageExportDownload() (any, error) {
	id, err := resourceParam(q, "taskId")
	if err != nil {
		return nil, err
	}
	host, err := resourceParam(q, "serverId")
	if err != nil {
		return nil, err
	}
	var raw, owner, key string
	err = q.row("select payload_json,created_by,coalesce(log_file_key,'') from tasks where id=? and task_type='IMAGE_OPERATION' and status='SUCCESS' and deleted_at is null", id).Scan(&raw, &owner, &key)
	missing := reject(404, "该任务没有可下载的镜像归档")
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	payload, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	op := obj(payload["imageOperation"])
	image := imageAction{ImageID: field(op, "imageId"), Reference: field(op, "reference")}
	if !dockerinventory.ImageID.MatchString(image.ImageID) || op["destination"] != "DOWNLOAD" || at(op, "source", "id") != host {
		return nil, missing
	}
	if q.user.Role != "ADMIN" && q.user.ID != owner {
		return nil, reject(403, "只能下载自己任务的镜像归档")
	}
	return openImageExport(id, key, image.archiveName())
}

func openImageExport(task, key, name string) (artifactDownload, error) {
	f, err := imagearchive.OpenDownload(taskLogDir(), task, key)
	if errors.Is(err, tasklog.ErrExportDirectory) || errors.Is(err, os.ErrInvalid) {
		return artifactDownload{}, reject(409, "镜像导出目录或文件无效")
	}
	if err != nil {
		return artifactDownload{}, reject(404, "镜像导出文件不存在")
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return artifactDownload{}, err
	}
	return artifactDownload{file: f, name: name, contentType: "application/gzip", size: info.Size()}, nil
}
