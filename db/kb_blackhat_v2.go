package db

import (
	"errors"
	"fmt"
)

// MigrateKBBlackhatV2 把源码里的内置条目正文同步回库。
//
// v1（kb_blackhat.go）只处理标题改名：按旧标题定位、按新标题取内容覆盖。
// 但正文里的「测试账号/沙箱/合规」这类授权测试口吻是在改名之后才换的，
// 那时旧标题已经不存在，v1 覆盖不到。这一批按当前标题做全量正文同步：
//
//   - 只覆盖 origin=seed 的内置条目；
//   - 用户自建 / 改过标题的条目 nkey 对不上，不会被碰；
//   - 正文唯一来源仍是 skills/*/kb-packs/*，这里不复制内容。
//
// 之后若再改文案，清掉 kb_blackhat_v2 的 flag 重启即可再刷一遍。
func (d *DB) MigrateKBBlackhatV2(root string) error {
	const flag = "kb_blackhat_v2"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	dirs, err := DiscoverKBPacks(root)
	if err != nil {
		return fmt.Errorf("kb blackhat v2 扫描内容包: %w", err)
	}
	ks := d.KB()
	for _, dir := range dirs {
		p, lerr := LoadKBPack(dir)
		if lerr != nil {
			continue
		}
		for _, in := range p.Entries {
			cur, gerr := ks.GetByNKey(kbNKey(in.Title))
			if errors.Is(gerr, ErrKBEntryNotFound) {
				continue
			}
			if gerr != nil {
				return fmt.Errorf("kb blackhat v2 查询 %q: %w", in.Title, gerr)
			}
			if cur.Origin != KBOriginSeed {
				continue
			}
			title, desc, detail, src := in.Title, in.Description, in.Detail, in.Source
			if _, perr := ks.Patch(cur.ID, KBEntryPatch{
				Title:       &title,
				Description: &desc,
				Detail:      &detail,
				Commands:    in.Commands,
				SetCommands: true,
				Tags:        in.Tags,
				SetTags:     true,
				Source:      &src,
			}); perr != nil {
				return fmt.Errorf("kb blackhat v2 更新 %q: %w", in.Title, perr)
			}
		}
	}
	return d.SetSetting(flag, "done")
}
