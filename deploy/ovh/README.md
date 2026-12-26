# OVH-LAX 的 sub2api 发布

线上入口为 `/root/sub2api-dev/deploy/release`。生产版本以 Compose 中的标签、容器内 `/app/sub2api` 的 SHA256 和当前工作进程为准。平滑发布保留容器，`docker ps` 可能仍显示启动时的镜像名。

## 构建、发布和回退

在独立输入目录放入以 9 位小写提交号命名的 Git bundle、`ui.tar.gz` 和覆盖两者的 `SHA256SUMS`。bundle 的 HEAD 指向新提交，增量基线须已存在于服务器的 `release.git`。前端包根目录包含 `index.html` 和 `assets/`。按需替换下列变量，发布和回退分别执行。

```bash
cd /root/sub2api-dev/deploy
sha=abcdef123
./release build "$sha" "/root/sub2api-dev/incoming/$sha"
cat "managed/$sha/qa.log"
./release publish "$sha"
```

回退时指定要撤销的版本。首次接管的 764813cba 沿用原有的 `access-20261226/publish.py rollback`。新版本使用以下命令。

```bash
./release rollback "$sha"
```

构建基于服务器固定运行镜像，校验镜像 ID、文件层和二进制。隔离 QA 通过后才写入发布目录。发布和回退均持有 `ovh-release.lock`。若前一版仍在排空，等工作进程退出后重试。失败日志在 `managed/<sha>.qa.log`，成功记录在 `managed/<sha>/`。

## 服务器布局

- `ovh/` 存放本目录脚本和服务器专用的 `qa.py`，后者接受一个候选镜像标签，创建临时数据库、Redis 和应用容器，执行现有业务回归及热切换验证。更新脚本时保留该文件。`deploy/release` 和 `deploy/swap.sh` 分别链接至 `ovh/release`、`ovh/swap.sh`。
- `release.git` 是增量构建的本地裸仓库。构建使用已有的 `/root/sub2api-dev/env.sh` 和离线 Go 模块，临时源码随构建结束清理。
- `sub2api-release-gc.timer` 每日 20:30 UTC 运行。仅轮转受管的已发布版本，保留当前版本、最近两个其他版本及两级回退依赖，跳过容器正在使用的镜像。发布记录、手动备份和旧流程镜像单独保留。空闲时清理超过 4 GiB 的 Go 构建缓存和超过 24 小时的测试程序。
- 计时、访问来源和上传汇总脚本固定在 `/opt/sub2api-ops/`。汇总、起点和可选的 `visitor.jsonl` 位于 `/var/lib/sub2api-ops/`。更新采集逻辑时独立同步脚本并核对三个 systemd 服务与快照水位。
