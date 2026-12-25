package destinations

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Addresses that carry a password are refused, and Brine refuses the same ones
// as the blocks do.
func TestAddresses(t *testing.T) {
	cases := []struct {
		kind, address string
		ok            bool
	}{
		{Restic, "rest:http://nas:8000/app", true},
		{Restic, "sftp:user@host:/path", true},
		{Restic, "sftp://user@host:22//path", true},
		{Restic, "s3:https://host/bucket", true},
		{Restic, "/repo", true},
		{Restic, "b2:bucket:path", true},
		{Restic, "rest:http://user:secret@nas/app", false},
		{Restic, "rest:http://token@nas/app", false},
		{Restic, "sftp:user:secret@host:/path", false},
		{Restic, "s3:https://key:secret@host/bucket", false},
		{Restic, "azure:container:/?sig=secret", false},
		{Rclone, "nas:backups", true},
		{Rclone, "nas:", true},
		{Rclone, ":sftp,pass=secret:path", false},
		{Rclone, "nas,pass=secret:path", false},
		{Rclone, "sftp://user:secret@host/path", false},
		{Rclone, "nas:user@host", false},
		{Rclone, "/just/a/folder", false},
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Log("no pkl: the blocks are not asked")
	}
	dir := t.TempDir()
	for _, module := range []string{"dill.pkl", "offsite.pkl", "restic.pkl", "rclone.pkl"} {
		body, err := os.ReadFile(filepath.Join("../../dill", module))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, module), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cases {
		if got := CheckAddress(c.kind, c.address) == nil; got != c.ok {
			t.Errorf("%s %q: taken %v", c.kind, c.address, got)
		}
		if pkl == "" {
			continue
		}
		module := filepath.Join(dir, "main.pkl")
		// Brine sets BACKUP_SECRETS even when the destination has none.
		text := "import \"" + c.kind + ".pkl\"\nlocal block = (" + c.kind + ") { address = read(\"env:ADDRESS\") }\n" +
			"env = block.snapshot.environment\nsecrets = block.secrets\n"
		if err := os.WriteFile(module, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(pkl, "eval", "--no-project", module)
		cmd.Env = []string{"HOME=" + dir}
		cmd.Args = append(cmd.Args[:2], append([]string{"--env-var", "ADDRESS=" + c.address, "--env-var", "BRINE_VAR_BACKUP_SECRETS="}, cmd.Args[2:]...)...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok {
			t.Errorf("block %s %q: taken %v: %s", c.kind, c.address, err == nil, out)
		}
	}
}

func TestSecretNames(t *testing.T) {
	for name, got := range map[string]string{
		"backup-password":              SecretName(Restic, ""),
		"backup-rclone":                SecretName(Rclone, ""),
		"backup-aws-secret-access-key": SecretName(Restic, "AWS_SECRET_ACCESS_KEY"),
	} {
		if got != name {
			t.Error(got, "is not", name)
		}
	}
}
