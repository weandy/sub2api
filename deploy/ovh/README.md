# OVH-LAX 的 sub2api 发布

线上入口为 `/root/sub2api-dev/deploy/release`。生产版本以 Compose 中的标签、容器内 `/app/sub2api` 的 SHA256 和当前工作进程为准。平滑发布保留容器，`docker ps` 可能仍显示启动时的镜像名。

## 依赖与预检

本地需要 Git、Python 3.11+、Node 和已按锁文件安装的 frontend 依赖。服务器需要 Linux、Python 3.11+、Bash、Git、GNU coreutils、flock、pgrep、fuser、Docker Engine、Compose v2、离线 Go 模块及 /proc 访问权限。发布器通过 sub2api-postgres 内的 psql 与管理后台共用系统操作锁，数据库名取自 Compose 中 sub2api 服务的 DATABASE_DBNAME，用户名取自 PostgreSQL 容器。切换期间后台更新、回退和重启会收到忙碌响应。主机文件锁覆盖受管发布、构建和清理，生产 swap 只能经持锁的发布入口执行。

先检查下列命令的结果。预演需要本地镜像和健康服务，会启动一次性、无网络的哈希校验容器。

```bash
cd /root/sub2api-dev/deploy
python3 -B -m unittest discover -s ovh
./release gc --dry-run
systemctl status sub2api-release-gc.timer
```

## 构建、发布和回退

本地在目标提交的干净前端工作区运行 `python -B deploy/ovh/ui.py <输入目录>/ui.tar.gz`，输出路径须为空。脚本调用本地 Vite，记录完整提交号、入口、静态和动态依赖以及各文件摘要。在同一次提交执行 `git bundle create <输入目录>/<sha>.bundle HEAD ^<上一版完整提交号>`，再生成 SHA256SUMS。每次重新构建前端先移走旧包。旧的无清单 UI 包需重新打包。

在独立输入目录放入以 9 位小写提交号命名的 Git bundle、`ui.tar.gz` 和覆盖两者的 `SHA256SUMS`。bundle 的 HEAD 指向新提交，增量基线须已存在于服务器的 `release.git`。前端包根目录包含 `index.html`、`assets/`、`.vite/manifest.json` 和 `ovh-ui.json`。按需替换下列变量，发布和回退分别执行。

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

在发布目录执行 `./release recover` 可把未完成的操作恢复至本次发布之前的版本，重复执行安全。若容器已停止、正在重启、缺失或恢复时连续三次健康检查失败，恢复程序核对旧镜像、备份、Compose 和操作锁后只重建 sub2api 服务，使用本地镜像并等待健康检查通过。冷恢复会断开现有连接。恢复失败会保留事务供重试。若外部操作改动了 Compose、基线镜像或备份，需先按事务记录核对并恢复对应文件或标签，再运行恢复命令。未结事务会阻止受管构建、发布和 GC。先核对恢复结果，再按需重新发布。

构建在 `managed/.staged-<sha>` 保存已通过 QA 的结果。打标签失败后，重新运行相同 build 或 adopt 命令可继续完成校验。未发布候选的基线改变时，重新执行 build 会核对服务器上的构建引用与 Git 祖先关系，复用已校验的同一镜像，重新运行隔离 QA 并更新基线。复验日志在 qa.log 与 qa-recheck.log 之间轮换，以 manifest 的 recheck 标记和摘要为准。存在分支分歧时先合入当前生产提交，再用新提交构建。

旧工具遗留的无标签未发布目录经核验后移至 `managed/.untagged-<sha>`。

运行 `./release gc --dry-run` 核对线上程序、两级回退依赖和拟退役版本。必需的清单、备份或镜像缺失，或者进程状态无法确定时，GC 停止删除。首次接管的 764813cba 为旧流程边界。回退后若父版本已被正常退役，GC 校验退役记录和留存备份后在该处停止追溯，可回退层数相应减少。

## 校验和故障处理

- 构建从固定镜像创建临时停止容器，将源码的备用定价资源和程序写入单层，再提交候选镜像。校验镜像配置、入口脚本、资源布局与摘要。遇到入口或资源布局变更时，先复核并升级基镜像。adopt 还校验原镜像与候选镜像合并后的文件系统差异。
- 新版 manifest 内的 qa 记录关联提交、镜像 ID、程序、运行资源及日志摘要。旧版本兼容完整的热切换、QA 和隔离环境清理成功记录。QA 失败时查对应日志，修正后重新构建。若正式标签丢失，先核对 manifest 镜像 ID 与程序摘要。仅在原 ID 仍存在且标签空缺时用 `docker tag <镜像ID> sub2api:v<version>-gpt62-<sha>` 恢复，随后执行预演。
- `live` 表示发布过，`rolled-back` 表示已回退，`retired` 表示产物已退役。当前服务版本取自渲染后的 Compose，并核对工作进程。默认 READY 等待 300 秒，排空预算 600 秒。发布期间每次探针间隔 200 毫秒，连续三次失败会通知切换脚本在 Docker 操作之间退出，发布进程等待脚本结束再恢复。回退遇到错误时保留事务，修正错误后执行 `./release recover`。数据库租约 90 分钟，持有主机锁的恢复命令可接续中断的租约。
- 每日维护对从未发布的完整候选保留最新两个和最近 72 小时的所有候选。过期后可用同一 SHA 重新构建。未完成的 .staged 目录保留供续办。工具创建并标记的临时构建目录、临时镜像标签和停止的构建容器满 24 小时后可回收。失败和退役 QA 日志保留 30 天。已合入当前版本且已退役的 build 分支可回收。工具只处理本项目资源。Go 缓存和测试产物清理独立报告错误。fuser 必须只识别出检查程序自身持有的描述符，其他情况保留文件。

## 服务器布局

- `ovh/` 存放本目录脚本和服务器专用的 `qa.py`，后者接受一个候选镜像标签，创建临时数据库、Redis 和应用容器，执行现有业务回归及热切换验证。更新脚本时保留该文件。`deploy/release` 和 `deploy/swap.sh` 分别链接至 `ovh/release`、`ovh/swap.sh`。
- `release.git` 是增量构建的本地裸仓库。构建使用已有的 `/root/sub2api-dev/env.sh` 和离线 Go 模块，临时源码随构建结束清理。
- `sub2api-release-gc.timer` 每日 20:30 UTC 运行。仅轮转受管的已发布版本，保留当前版本、最近两个其他版本及两级回退依赖，跳过容器正在使用的镜像。发布记录、手动备份和旧流程镜像单独保留。空闲时清理超过 4 GiB 的 Go 构建缓存和超过 24 小时的测试程序。
- 计时、访问来源和上传汇总脚本固定在 `/opt/sub2api-ops/`。汇总、起点和可选的 `visitor.jsonl` 位于 `/var/lib/sub2api-ops/`。更新采集逻辑时独立同步脚本并核对三个 systemd 服务与快照水位。
