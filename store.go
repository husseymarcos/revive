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
		if bucket == "" || strings.ContainsAny(bucket, "/ \t\r\n") {
			return nil, fmt.Errorf("`to` is %q: use r2://bucket or an absolute path", to)
		}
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

// folderJoin joins a key onto the store root, refusing anything that
// would land outside it. Revive's own keys cannot escape, but a store
// should not have to trust its callers to keep that true.
func folderJoin(root, key string) (string, error) {
	rel := filepath.Clean(filepath.FromSlash(key))
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe store key %q", key)
	}
	return filepath.Join(root, rel), nil
}

func (s folderStore) join(key string) (string, error) { return folderJoin(string(s), key) }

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
	dir, err := s.join(folder)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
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
		// One that points nowhere (a dangling symlink, a folder being
		// renamed) must not stop the other apps from listing.
		p, jerr := s.join(folder)
		if jerr != nil {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if !slug.MatchString(path.Base(folder)) || !st.IsDir() {
			continue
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
	target, err := s.join(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	// A unique temporary name, in the same folder so the rename is atomic:
	// two uploads of one key must not write through each other's file.
	out, err := os.CreateTemp(filepath.Dir(target), ".revive-part-*")
	if err != nil {
		return err
	}
	part := out.Name()
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return errors.Join(err, os.Remove(part))
	}
	if err := os.Rename(part, target); err != nil {
		return errors.Join(err, os.Remove(part))
	}
	return nil
}

func (s folderStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	target, err := s.join(key)
	if err != nil {
		return nil, err
	}
	return os.Open(target)
}

func (s folderStore) Delete(_ context.Context, key string) error {
	target, err := s.join(key)
	if err != nil {
		return err
	}
	// Deleting what is already gone is not a failure, here as on R2:
	// pruning races a folder someone tidied by hand.
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
