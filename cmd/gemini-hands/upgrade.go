package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/luckfu/gemini-hands/internal/upgrade"
	"github.com/luckfu/gemini-hands/internal/version"
)

func runUpgrade(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(errOut)
	checkOnly := fs.Bool("check", false, "Only check whether a newer release is available without downloading")
	repo := fs.String("repo", "", "GitHub repository in owner/name format (default "+upgrade.DefaultRepo+")")
	force := fs.Bool("force", false, "Download and install even if current version is up to date")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ctx := context.Background()
	fmt.Fprintf(out, "当前版本：v%s\n", strings.TrimPrefix(version.Version, "v"))
	fmt.Fprintf(out, "正在检查更新（仓库：%s）...\n", upgrade.ResolveRepo(*repo))

	info, err := upgrade.CheckLatest(ctx, *repo, version.Version)
	if err != nil {
		fmt.Fprintf(errOut, "检查更新失败：%v\n", err)
		return 1
	}

	fmt.Fprintf(out, "最新版本：v%s", info.LatestVersion)
	if !info.PublishedAt.IsZero() {
		fmt.Fprintf(out, "（发布时间 %s）", info.PublishedAt.Local().Format("2006-01-02"))
	}
	fmt.Fprintln(out)
	if info.ReleaseURL != "" {
		fmt.Fprintf(out, "发布页面：%s\n", info.ReleaseURL)
	}
	if info.Notes != "" {
		fmt.Fprintf(out, "\n更新说明：\n%s\n", info.Notes)
	}

	if !info.HasUpdate && !*force {
		fmt.Fprintln(out, "\n当前已是最新版本，无需升级。")
		return 0
	}

	if *checkOnly {
		if info.AssetName != "" {
			fmt.Fprintf(out, "\n发现新版本（安装包：%s），运行 `gemini-hands upgrade` 即可自动下载并替换。\n", info.AssetName)
		} else {
			fmt.Fprintln(out, "\n发现新版本，但该 Release 未包含当前平台的预编译二进制，请前往发布页面手动下载。")
		}
		return 0
	}

	if info.AssetURL == "" {
		fmt.Fprintln(errOut, "错误：该 Release 未找到适用于当前操作系统/架构的安装包，请前往发布页面手动下载。")
		return 1
	}

	fmt.Fprintf(out, "\n正在下载 %s ...\n", info.AssetName)
	res, err := upgrade.Apply(ctx, info, "")
	if err != nil {
		fmt.Fprintf(errOut, "升级失败：%v\n", err)
		return 1
	}
	if res.ChecksumVerified {
		fmt.Fprintln(out, "SHA-256 校验通过。")
	} else {
		warn := res.ChecksumWarning
		if warn == "" {
			warn = "本次下载未做 SHA-256 校验"
		}
		fmt.Fprintf(out, "⚠ %s\n", warn)
	}
	fmt.Fprintf(out, "升级完成！已替换为 v%s。\n", info.LatestVersion)
	if res.BackupPath != "" {
		fmt.Fprintf(out, "旧版本已临时备份为：%s（下次启动时将自动清理）\n", res.BackupPath)
	}
	fmt.Fprintln(out, "如果服务正在后台运行，请重启服务（例如运行 scripts\\reload-bg.cmd 或在系统托盘点击「重启服务」）。")
	return 0
}
