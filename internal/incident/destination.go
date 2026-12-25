package incident

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/watch"
)

const (
	backupPrefix = "ba-incident-"
	backupSuffix = ".jsonl.gz"
	backupTime   = "20060102T150405Z"
	// temporaryPrefix is for a file that is not complete.
	temporaryPrefix = ".ba-incident-"
)

// BackupFile is a backup of a destination.
type BackupFile struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	Size int64     `json:"size"`
}

func backupName(at time.Time) string {
	return backupPrefix + at.UTC().Format(backupTime) + backupSuffix
}

// newBackupFile reads the name of a file. Any other file of the destination is left alone.
func newBackupFile(name string, size int64) (BackupFile, bool) {
	text, starts := strings.CutPrefix(name, backupPrefix)
	text, ends := strings.CutSuffix(text, backupSuffix)
	at, err := time.Parse(backupTime, text)
	return BackupFile{name, at, size}, starts && ends && err == nil
}

// place is where backups are kept.
type place interface {
	// put keeps a file whole, or not at all.
	put(ctx context.Context, name string, file *os.File) error
	list(ctx context.Context) ([]BackupFile, error)
	open(ctx context.Context, name string) (io.ReadCloser, error)
	remove(ctx context.Context, name string) error
}

type directory string

// withoutPath makes an error of a file shorter: the pages do not show the paths.
func withoutPath(err error) error {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err
	}
	var linkError *os.LinkError
	if errors.As(err, &linkError) {
		return linkError.Err
	}
	return err
}

func (d directory) put(_ context.Context, name string, from *os.File) error {
	// It is not created: if a disk is not mounted, the backups must not go somewhere else.
	file, err := os.CreateTemp(string(d), temporaryPrefix) // Only for this user.
	if err != nil {
		return withoutPath(err)
	}
	_, err = io.Copy(file, from)
	if err = errors.Join(err, file.Sync(), file.Close()); err == nil {
		err = os.Rename(file.Name(), filepath.Join(string(d), name))
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return withoutPath(err)
	}
	if parent, err := os.Open(string(d)); err == nil { // Its new name must survive a power cut.
		_ = parent.Sync()
		_ = parent.Close()
	}
	return nil
}

func (d directory) list(context.Context) ([]BackupFile, error) {
	entries, err := os.ReadDir(string(d))
	if err != nil {
		return nil, withoutPath(err)
	}
	var list []BackupFile
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if strings.HasPrefix(entry.Name(), temporaryPrefix) && time.Since(info.ModTime()) > backupTimeout {
			_ = os.Remove(filepath.Join(string(d), entry.Name())) // Left by a crash.
		}
		if one, ok := newBackupFile(entry.Name(), info.Size()); ok {
			list = append(list, one)
		}
	}
	return list, nil
}

func (d directory) open(_ context.Context, name string) (io.ReadCloser, error) {
	file, err := os.Open(filepath.Join(string(d), name))
	return file, withoutPath(err)
}

func (d directory) remove(_ context.Context, name string) error {
	return withoutPath(os.Remove(filepath.Join(string(d), name)))
}

// S3 is a bucket of Amazon S3, or of a compatible storage.
type S3 struct {
	Bucket, Region string
	// Prefix is added to the names. It ends with a slash, or is empty.
	Prefix string
	// Endpoint is only for the storages that are not Amazon.
	Endpoint *url.URL
	// AccessKey is empty to use the environment, the files or the role of the machine, as the
	// tools of AWS do.
	AccessKey, SecretKey, SecretKeyFile string
	TLS                                 httpclient.TLS
}

func (c *S3) secret() (string, error) {
	if c.SecretKeyFile == "" {
		return c.SecretKey, nil
	}
	content, err := os.ReadFile(c.SecretKeyFile)
	return strings.TrimSpace(string(content)), err
}

func (c *S3) address(key string) *url.URL {
	if c.Endpoint != nil {
		return c.Endpoint.JoinPath(c.Bucket, key)
	}
	host := "s3." + c.Region + ".amazonaws.com"
	if strings.HasPrefix(c.Region, "cn-") {
		host += ".cn"
	}
	if strings.Contains(c.Bucket, ".") { // The certificate would not match.
		return &url.URL{Scheme: "https", Host: host, Path: "/" + c.Bucket + "/" + key}
	}
	return &url.URL{Scheme: "https", Host: c.Bucket + "." + host, Path: "/" + key}
}

func (c *S3) credentials(ctx context.Context) (aws.Credentials, error) {
	if c.AccessKey != "" {
		secret, err := c.secret()
		return aws.Credentials{AccessKeyID: c.AccessKey, SecretAccessKey: secret}, withoutPath(err)
	}
	config, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return aws.Credentials{}, errors.New("the configuration of AWS of this machine is invalid")
	}
	found, err := config.Credentials.Retrieve(ctx)
	if err != nil {
		return found, errors.New("this machine has no credentials for AWS: set access_key, or give it a role")
	}
	return found, nil
}

// emptyHash is the SHA-256 of nothing.
const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// do sends a request, and returns the answer if it is a success. The errors have no address.
func (c *S3) do(ctx context.Context, method, key string, query url.Values, body *os.File) (*http.Response, error) {
	address := c.address(key)
	address.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	request, err := http.NewRequestWithContext(ctx, method, address.String(), nil)
	if err != nil {
		return nil, errors.New("invalid address")
	}
	hash := emptyHash
	if body != nil {
		sum := sha256.New()
		size, err := io.Copy(sum, body)
		if err != nil {
			return nil, withoutPath(err)
		}
		if _, err := body.Seek(0, io.SeekStart); err != nil {
			return nil, withoutPath(err)
		}
		hash = hex.EncodeToString(sum.Sum(nil))
		request.Body, request.ContentLength = io.NopCloser(body), size
		request.Header.Set("Content-Type", "application/gzip")
	}
	request.Header.Set("X-Amz-Content-Sha256", hash)
	credentials, err := c.credentials(ctx)
	if err != nil {
		return nil, err
	}
	err = v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }).SignHTTP(ctx, credentials, request, hash, "s3", cmp.Or(c.Region, "us-east-1"), time.Now())
	if err != nil {
		return nil, errors.New("the request cannot be signed")
	}
	tls, err := c.TLS.Load()
	if err != nil {
		return nil, withoutPath(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig, transport.ResponseHeaderTimeout, transport.DisableKeepAlives = tls, 2*time.Minute, true
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		var urlError *url.Error
		if errors.As(err, &urlError) {
			err = urlError.Err
		}
		return nil, err
	}
	if response.StatusCode/100 == 2 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	var refused struct{ Code, Message string }
	if data, err := io.ReadAll(io.LimitReader(response.Body, 64<<10)); err == nil && xml.Unmarshal(data, &refused) == nil && refused.Code != "" {
		return nil, fmt.Errorf("refused: %s: %s", refused.Code, watch.OneLine(cmp.Or(refused.Message, "no reason")))
	}
	return nil, fmt.Errorf("HTTP status %s", response.Status)
}

func (c *S3) put(ctx context.Context, name string, file *os.File) error {
	response, err := c.do(ctx, http.MethodPut, c.Prefix+name, nil, file)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

func (c *S3) list(ctx context.Context) (list []BackupFile, err error) {
	query := url.Values{"list-type": {"2"}, "prefix": {c.Prefix + backupPrefix}}
	for range 1000 {
		var page struct {
			IsTruncated           bool
			NextContinuationToken string
			Contents              []struct {
				Key  string
				Size int64
			}
		}
		response, err := c.do(ctx, http.MethodGet, "", query, nil)
		if err != nil {
			return nil, err
		}
		err = xml.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&page)
		_ = response.Body.Close()
		if err != nil {
			return nil, errors.New("the answer is not the one of S3: check endpoint")
		}
		for _, one := range page.Contents {
			if file, ok := newBackupFile(strings.TrimPrefix(one.Key, c.Prefix), one.Size); ok {
				list = append(list, file)
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
	return list, nil
}

func (c *S3) open(ctx context.Context, name string) (io.ReadCloser, error) {
	response, err := c.do(ctx, http.MethodGet, c.Prefix+name, nil, nil)
	if err != nil {
		return nil, err
	}
	return response.Body, nil
}

func (c *S3) remove(ctx context.Context, name string) error {
	response, err := c.do(ctx, http.MethodDelete, c.Prefix+name, nil, nil)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// newestFirst sorts backups.
func newestFirst(list []BackupFile) {
	slices.SortFunc(list, func(a, b BackupFile) int { return b.At.Compare(a.At) })
}
