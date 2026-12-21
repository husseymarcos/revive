package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Store keeps archives under keys like "bulbasaur/bulto/20261221T163732Z.tar.gz".
type Store interface {
	List(ctx context.Context, folder string) ([]string, error)
	Put(ctx context.Context, key, file string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// OpenStore reads `to`: r2://bucket, or an absolute path to a local folder.
func OpenStore(to string) (Store, error) {
	if bucket, ok := strings.CutPrefix(to, "r2://"); ok {
		var missing []string
		env := func(name string) string {
			v := os.Getenv(name)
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

func (s *bucketStore) List(ctx context.Context, folder string) ([]string, error) {
	var keys []string
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: folder + "/"}) {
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

func (s folderStore) List(_ context.Context, folder string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(string(s), folder))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var keys []string
	for _, e := range entries {
		keys = append(keys, folder+"/"+e.Name())
	}
	return keys, err
}

func (s folderStore) Put(_ context.Context, key, file string) error {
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
