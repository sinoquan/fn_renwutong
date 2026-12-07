#!/bin/bash
# 每次改动后的自动部署 + 验证：把构建产物铺到已安装目录，跑起来并自检
# 2.0.21 起包名是 renwutong。fnOS 应用中心安装后的实际布局是：
#   包元数据  /var/apps/renwutong/{cmd,config,manifest,wizard}
#   程序本体  /vol1/@appcenter/renwutong/{renwutong,web,rules,rules-extra,seed,ui}
#   用户数据  /vol1/@appdata/renwutong
# 注意：程序本体不在 /var/apps/*/target（那是旧侧载布局），铺错位置等于没更新。
set -e
APP=renwutong
P=/var/apps/$APP
A=$(ls -d /vol*/@appcenter/$APP | head -1)
D=$(ls -d /vol*/@appdata/$APP | head -1)
echo "appdata=$A pkg=$P data=$D"

# 解压最新上传的包（漏了这一步会部署成上一次的残留内容）
rm -rf /tmp/deploy && mkdir -p /tmp/deploy
tar -xzf /tmp/fpk-src.tar.gz -C /tmp/deploy

appcenter-cli stop $APP >/dev/null 2>&1 || true
sleep 2
pkill -f "renwutong --port" 2>/dev/null || true
# 兼容从旧包名启动的进程
pkill -f "aiqiandao --port" 2>/dev/null || true
sleep 1

cp -f /tmp/deploy/app/renwutong "$A/renwutong"
chmod 755 "$A/renwutong"

rm -rf "$A/web" "$A/rules" "$A/rules-extra" "$A/seed"
cp -r /tmp/deploy/app/web "$A/web"
[ -d /tmp/deploy/app/rules ] && cp -r /tmp/deploy/app/rules "$A/rules"
[ -d /tmp/deploy/app/rules-extra ] && cp -r /tmp/deploy/app/rules-extra "$A/rules-extra"
[ -d /tmp/deploy/app/seed ] && cp -r /tmp/deploy/app/seed "$A/seed"
chown -R $APP:$APP "$A"

# 启动脚本与 manifest 在包目录，必须单独更新，否则应用中心还显示旧版本号
if [ -f /tmp/deploy/cmd/main ]; then
  cp -f /tmp/deploy/cmd/main "$P/cmd/main"
  chmod 755 "$P/cmd/main"
fi
[ -f /tmp/deploy/manifest ] && cp -f /tmp/deploy/manifest "$P/manifest"

# 内置站点资料随版本覆盖；db / keyring / sites.json 一律不碰
mkdir -p "$D/icons" "$D/donate"
[ -f "$A/seed/site-meta.json" ] && cp -f "$A/seed/site-meta.json" "$D/site-meta.json"
# 巡检结果是运行时数据（每轮全量巡检写回），只在缺失时铺种子，不能每次部署都拿仓库里的
# 旧快照覆盖——否则巡检刚查到的结果一部署就丢，站点页又回到"一半站点没巡检过"。
[ -f "$A/seed/site-alive.json" ] && [ ! -f "$D/site-alive.json" ] && cp "$A/seed/site-alive.json" "$D/site-alive.json"
[ -d "$A/seed/icons" ] && cp -n "$A/seed/icons/"* "$D/icons/" 2>/dev/null || true
[ -d "$A/seed/donate" ] && cp -n "$A/seed/donate/"* "$D/donate/" 2>/dev/null || true
chown -R $APP:$APP "$D"

appcenter-cli start $APP >/dev/null 2>&1 || true
sleep 6

echo "--- listen"; ss -lnt 2>/dev/null | grep 35432 || echo NO_LISTEN
echo "--- status"; appcenter-cli status $APP
echo "--- version"; curl -s http://127.0.0.1:35432/api/overview | head -c 160
echo
echo "--- log"; tail -6 "$D/app.log" 2>/dev/null
