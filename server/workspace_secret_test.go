package server

import (
	"os"
	"path/filepath"
	"testing"
)

// 平台密钥文件不可通过工作区文件管理器删除（移植内部 477af504 的可移植部分）：
// jwt.key 能自签登录 token，vault.key 是凭据保险库主密钥，data/tls 下的
// key.pem/ca.key 能冒充站点证书。DELETE 必须按密钥拦截。
func TestWorkspaceSecretDeleteBlocked(t *testing.T) {
	s := &Server{}
	s.m = &Manager{dir: t.TempDir()}

	// 预置密钥文件与 tls 目录（wsSecret 对不存在的路径按 404 口径交给上层，
	// 这里造出真实文件走 delete 同款判定）。
	for _, rel := range []string{"jwt.key", "vault.key", "tls/key.pem", "tls/ca.key"} {
		abs := filepath.Join(s.m.dir, rel)
		if err := mkdirAndWrite(abs); err != nil {
			t.Fatal(err)
		}
	}
	secrets := []string{"jwt.key", "vault.key", "tls", "tls/key.pem", "tls/ca.key"}
	for _, rel := range secrets {
		abs, ok := s.wsResolve(rel)
		if !ok {
			t.Fatalf("resolve failed for %q", rel)
		}
		if !s.wsSecret(abs) {
			t.Errorf("%q must be treated as a platform secret", rel)
		}
	}
	// 普通文件不受影响。
	normal := filepath.Join(s.m.dir, "uploads", "notes.md")
	if err := mkdirAndWrite(normal); err != nil {
		t.Fatal(err)
	}
	abs, _ := s.wsResolve("uploads/notes.md")
	if s.wsSecret(abs) {
		t.Error("uploads/notes.md must NOT be treated as a secret")
	}
	// 同名但不同目录不误伤（用户自己的 notes 叫 vault.key 时按名拦截是预期口径；
	// 这里只验证子目录里的普通文件名不受 tls 目录影响）。
	sub := filepath.Join(s.m.dir, "uploads", "key.pem")
	if err := mkdirAndWrite(sub); err != nil {
		t.Fatal(err)
	}
	abs2, _ := s.wsResolve("uploads/key.pem")
	if s.wsSecret(abs2) {
		t.Error("uploads/key.pem is user data, not a platform secret")
	}
}

func mkdirAndWrite(path string) error {
	// 简化测试工具：建目录 + 写占位内容。
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("test"), 0o600)
}
