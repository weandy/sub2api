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

## 发布中断与恢复

发布和回退先持久化 `ovh-transaction.json`。切换确认要求只有一个工作进程、健康接口 Boot ID 稳定、进程和磁盘程序摘要一致，且 Compose 的 sub2api 服务、镜像 ID 和发布清单匹配。长连接排空期间命令会继续等待，切换轮询预算为 960 秒。

在发布目录执行 `./release recover` 可把未完成的操作恢复至本次发布之前的版本，重复执行安全。若外部操作改动了 Compose、基线镜像或备份，需先按事务记录核对并恢复对应文件或标签，再运行恢复命令。未结事务会阻止受管构建、发布和 GC。先核对恢复结果，再按需重新发布。

构建在 `managed/.staged-<sha>` 保存已通过 QA 的结果。打标签失败后，重新运行相同 build 或 adopt 命令可继续完成校验。旧工具遗留的无标签未发布目录经核验后移至 `managed/.untagged-<sha>`。

运行 `./release gc --dry-run` 核对线上程序、两级回退依赖和拟退役版本。必需的清单、备份或镜像缺失，或者进程状态无法确定时，GC 停止删除。首次接管的 764813cba 为旧流程边界。

## 服务器布局

- `ovh/` 存放本目录脚本和服务器专用的 `qa.py`，后者接受一个候选镜像标签，创建临时数据库、Redis 和应用容器，执行现有业务回归及热切换验证。更新脚本时保留该文件。`deploy/release` 和 `deploy/swap.sh` 分别链接至 `ovh/release`、`ovh/swap.sh`。
- `release.git` 是增量构建的本地裸仓库。构建使用已有的 `/root/sub2api-dev/env.sh` 和离线 Go 模块，临时源码随构建结束清理。
- `sub2api-release-gc.timer` 每日 20:30 UTC 运行。仅轮转受管的已发布版本，保留当前版本、最近两个其他版本及两级回退依赖，跳过容器正在使用的镜像。发布记录、手动备份和旧流程镜像单独保留。空闲时清理超过 4 GiB 的 Go 构建缓存和超过 24 小时的测试程序。
- 计时、访问来源和上传汇总脚本固定在 `/opt/sub2api-ops/`。汇总、起点和可选的 `visitor.jsonl` 位于 `/var/lib/sub2api-ops/`。更新采集逻辑时独立同步脚本并核对三个 systemd 服务与快照水位。
