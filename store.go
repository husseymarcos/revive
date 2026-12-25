package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Store keeps archives under keys like "bulbasaur/bulto/20261221T163732Z.tar.gz".
type Store interface {
	List(ctx context.Context, folder string) ([]string, error)
	// ListApps lists what is in every app's folder of a machine, at once.
	ListApps(ctx context.Context, machine string) ([]string, error)
	Put(ctx context.Context, key, file string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// OpenStore reads `to`: r2://bucket, or an absolute path to a local folder.
// The R2 keys come from secrets (nil reads the process environment, for
// callers that have not loaded a config yet).
func OpenStore(to string, secrets ...Secrets) (Store, error) {
	var keys Secrets
	if len(secrets) > 0 {
		keys = secrets[0]
	}
	if bucket, ok := strings.CutPrefix(to, "r2://"); ok {
		var missing []string
		env := func(name string) string {
			v := keys.Get(name)
			if v == "" {
				missing = append(missing, name)
			}
			return v
		}
		account, id, secret := env("R2_ACCOUNT_ID"), env("R2_ACCESS_KEY_ID"), env("R2_SECRET_ACCESS_KEY")
		if missing != nil {
			return nil, fmt.Errorf("missing environment variables: %s", strings.Join(missing, ", "))
		}
		c, err := minio.New(account+".r2.cloudflarestorage.com", &minio.Options{
			Creds: credentials.NewStaticV4(id, secret, ""), Secure: true, Region: "auto",
		})
		return &bucketStore{c, bucket}, err
	}
	if !filepath.IsAbs(to) {
		return nil, fmt.Errorf("`to` is %q: use r2://bucket or an absolute path", to)
	}
	return folderStore(to), nil
}

type bucketStore struct {
	c      *minio.Client
	bucket string
}

// folderPrefix normalizes a folder argument so both adapters build the
// same keys: no leading or trailing slash. An empty folder lists the root.
func folderPrefix(folder string) string {
	return strings.Trim(strings.TrimPrefix(folder, "/"), "/")
}

func (s *bucketStore) List(ctx context.Context, folder string) ([]string, error) {
	return s.list(ctx, folder, false)
}

// ListApps takes one request per 1000 keys, however many apps there are.
func (s *bucketStore) ListApps(ctx context.Context, machine string) ([]string, error) {
	return s.list(ctx, machine, true)
}

func (s *bucketStore) list(ctx context.Context, folder string, recursive bool) ([]string, error) {
	prefix := folderPrefix(folder)
	if prefix != "" {
		prefix += "/"
	}
	var keys []string
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: recursive}) {
		if o.Err != nil {
			return nil, o.Err
		}
		keys = append(keys, o.Key)
	}
	return keys, nil
}

func (s *bucketStore) Put(ctx context.Context, key, file string) error {
	_, err := s.c.FPutObject(ctx, s.bucket, key, file, minio.PutObjectOptions{ContentType: "application/gzip"})
	return err
}

func (s *bucketStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
}

func (s *bucketStore) Delete(ctx context.Context, key string) error {
	return s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

type folderStore string

// destination is the folder-store root, checked on every use: a missing
// destination (an unmounted backup disk, say) is an error, never an empty
// destination to be quietly recreated on this machine's own disk, where
// the backups would be lost with it. A missing machine/app folder under an
// existing destination is simply an app with no backups yet.
func (s folderStore) destination() error {
	root := string(s)
	st, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("backup folder %s is not there: %w (is the disk mounted?)", root, err)
	}
	if !st.IsDir() {
		return fmt.Errorf("backup folder %s is a file, not a folder", root)
	}
	return nil
}

func (s folderStore) List(_ context.Context, folder string) ([]string, error) {
	if err := s.destination(); err != nil {
		return nil, err
	}
	folder = folderPrefix(folder)
	entries, err := os.ReadDir(filepath.Join(string(s), filepath.FromSlash(folder)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		if folder == "" {
			keys = append(keys, e.Name())
		} else {
			keys = append(keys, folder+"/"+e.Name())
		}
	}
	return keys, nil
}

func (s folderStore) ListApps(ctx context.Context, machine string) ([]string, error) {
	folders, err := s.List(ctx, machine)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, folder := range folders {
		// Stat, not the directory entry: an app's folder may be a symlink.
		st, err := os.Stat(filepath.Join(string(s), filepath.FromSlash(folder)))
		if !slug.MatchString(path.Base(folder)) || err == nil && !st.IsDir() {
			continue
		}
		if err != nil {
			return nil, err
		}
		in, err := s.List(ctx, folder)
		if err != nil {
			return nil, err
		}
		keys = append(keys, in...)
	}
	return keys, nil
}

func (s folderStore) Put(_ context.Context, key, file string) error {
	if err := s.destination(); err != nil {
		return err
	}
	target := filepath.Join(string(s), key)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return errors.Join(err, os.Remove(target+".part"))
	}
	return os.Rename(target+".part", target)
}

func (s folderStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	return os.Open(filepath.Join(string(s), key))
}

func (s folderStore) Delete(_ context.Context, key string) error {
	return os.Remove(filepath.Join(string(s), key))
}
