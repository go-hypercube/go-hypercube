# File storage

The `storage` package defines typed storage registration, streaming object
operations, signed transfers, and resumable multipart uploads. It has no provider
SDK dependency. The independent `hypercube-storage-local` and
`hypercube-storage-s3` modules implement the same `Store` contract.

## Register destinations

A disk is a configured destination, such as an S3 bucket or a managed local
directory. Applications declare keys independently of the driver:

```go
var (
    Uploads = storage.NewDiskKey("uploads")
    Exports = storage.NewDiskKey("exports")
)

files, err := storage.NewManager(map[storage.DiskKey]storage.Store{
    Uploads: uploadsStore,
    Exports: exportsStore,
})
if err != nil {
    return err
}

options.Storage = files // options is your existing app.Options.
application, err := app.New(&options)
if err != nil {
    return err
}

uploads, err := application.Storage().Disk(Uploads)
if err != nil {
    return err
}
```

`Disk` accepts `DiskKey`, so raw string lookups do not compile. Equal labels
identify the same registration. The manager copies its registration map and
rejects blank labels and nil stores, including typed nil pointers. Registrations
are immutable, there is no default disk, and unknown keys return
`storage.ErrDiskNotFound`. An application without `Options.Storage` receives an
empty manager; storage is optional.

`Storage()` returns the same manager on the host application, `web.Context`, and
plugin, job, command, and seeder app scopes. A disk key can select local storage in
development and S3 in production without changing its consumers. Multiple keys
may use different instances of the same driver.

The application retains the manager in a private field and passes it explicitly
to scoped app constructors. Configure it through `app.Options.Storage`;
service-container bindings do not replace the manager returned by `Storage()`.

See the [local driver](../../hypercube-storage-local/README.md) and
[S3 driver](../../hypercube-storage-s3/README.md) for construction and runnable
examples. The host owns injected drivers and clients. Drain requests and close
readers before closing local storage; application shutdown does not close stores.

## Streaming and objects

```go
info, err := uploads.Put(ctx, "avatars/user-123.png", request.Body, storage.PutOptions{
    ContentType: "image/png",
    Metadata: map[string]string{"Owner": "user-123"},
})
if err != nil {
    return err
}

object, err := uploads.Open(ctx, info.Key)
if err != nil {
    return err
}
defer object.Close()

_, err = io.Copy(destination, object)
return err
```

`Put` accepts unknown-length `io.Reader` input and does not close it. Upload
buffering is bounded by driver configuration, rather than object size. `Open`
returns a streaming `Reader` with detached attributes through `Info()`; callers
must close it and keep its context alive until finished. Arbitrary source readers
must themselves unblock on cancellation. Drivers do not create an orphaned
goroutine to interrupt a blocking `Read`.

Pass request contexts through handlers. Use explicit deadlines for jobs and
other nonrequest operations. A transport failure can leave a write's committed
outcome uncertain; reconcile state instead of blindly retrying a consumed reader.
Local read/assembly failures before publication preserve the previous object.

Mutation results are attribute observations after publication. On an unversioned
backend another writer can replace the object before those attributes are read;
an ETag only validates content and does not attest metadata or publication
identity. The S3 driver pins immutable, non-null provider versions when available
and returns
`ErrObjectChanged` when a known publication's metadata conflicts with the
observation. A resumed unversioned multipart completion has no stored metadata
witness and returns the observed snapshot. Mutable `null` versions in
versioning-suspended buckets have the same observation semantics. `Reader.Info()`
always belongs to the same response as its bytes. Applications that need per-write metadata identity
must serialize writes or use a backend with version-bound observations.

Object keys are valid UTF-8 relative slash paths of at most 1024 bytes. Empty
segments, `.`/`..`, backslashes, and control characters are rejected without
silently cleaning input. Keys `a` and `a/b` can coexist on both drivers. There is
no directory creation API.

Content type defaults to `application/octet-stream`. It must be a complete MIME
type/subtype in valid UTF-8, without HTTP-forbidden controls or surrounding
whitespace. Metadata keys are
case-insensitive ASCII HTTP tokens, normalized to lowercase. Case collisions are
rejected. Values must be printable ASCII without leading/trailing spaces, which
HTTP transports would otherwise trim; combined key/value bytes cannot exceed
2 KiB. Metadata maps returned to callers are detached. ETags are opaque version
validators, including provider quoting; do not assume they are MD5 checksums.

`Stat` returns attributes or `ErrNotFound`. `Delete` succeeds for absent objects.
`Copy(ctx, source, destination)` operates inside one store, overwrites the
destination, and preserves content metadata. Self-copy is equivalent to `Stat`.
Cross-store copies, move operations, ACL management, and provider versioning are
outside the portable contract.

## Listing

```go
options := storage.ListOptions{Prefix: "reports/", Limit: 100}
for {
    page, err := exports.List(ctx, options)
    if err != nil {
        return err
    }
    for _, object := range page.Objects {
        fmt.Println(object.Key, object.Size)
    }
    if page.NextToken == "" {
        break
    }
    options.Token = page.NextToken
}
```

Listing is flat and ordered by key. An empty prefix selects all keys. The default
page size is 100 and the maximum is 1000. A continuation token belongs to its
store and original prefix. Concurrent modifications may change later pages; a
listing is not a snapshot. Summaries omit user metadata; use `Stat` when needed.

## Signed transfers

```go
grant, err := uploads.SignPut(ctx, "avatars/user-123.png", storage.PutSignOptions{
    Expiry: 15 * time.Minute,
    PutOptions: storage.PutOptions{ContentType: "image/png"},
})
if err != nil {
    return err
}
// Return grant.URL, grant.Method, grant.Headers and grant.ExpiresAt to the
// authorized client through the application's chosen response format.
```

`SignGet` produces a download grant; `SignPut` produces a single-request upload
grant with selected content metadata. Clients must send the returned HTTP method and
headers. Download links support HTTP ranges. Local storage requires optional
signing configuration and an explicitly mounted HTTP handler; unconfigured
signing returns `ErrSigningUnavailable`.

Header binding follows backend canonicalization. Native S3 signatures can accept
spacing-equivalent Content-Type and metadata headers under the same grant; they
do not authenticate byte-exact whitespace. Always send the issued headers
unchanged. Local HMAC transfers may enforce stricter equality.

Expiry must be an explicit positive whole-second duration of at most seven days.
Provider credentials can expire sooner. Grants are reusable bearer credentials
until expiry, checked at the start of each request. Keep them out of logs.

The portable API does not promise an exact uploaded size. Applications validate
completed sizes against their policies. Local HTTP transfers have a configured
finite limit; S3 enforces provider limits. Use client multipart for larger
uploads. When mounting a local handler through `web.FromHTTP`, explicitly choose
appropriate `web.Options.MaxBodyBytes`, `ReadTimeout`, and `WriteTimeout`; the
framework defaults are 1 MiB and 30 seconds. Choose API routes for signed PUTs so
browser session and CSRF form processing do not consume the transfer body.

## Resumable client multipart

Applications expose their own authenticated control routes and persist the
association between the user, selected disk, and returned `Upload`:

1. `BeginMultipart(ctx, key, options)` creates an upload and fixes its attributes.
2. `SignPart(ctx, upload, number, options)` grants a PUT for one part. The client
   retains its response ETag exactly. Uploading the same number replaces that part.
3. `ListParts` returns accepted part numbers, sizes, and ETags in paginated order,
   allowing the client to resume after interruption.
4. `CompleteMultipart(ctx, upload, parts)` takes contiguous ascending parts
   starting at one with their current ETags and publishes the assembled object.
5. `AbortMultipart` discards incomplete work and is safe to repeat.

Part numbers range from 1 to 10000. Each part is at most 5 GiB; nonfinal parts
must be at least 5 MiB. Before completion, uploaded parts are invisible to
ordinary object reads. Completion or abort ends an upload. A later completion
returns `ErrUploadNotFound`; an uncertain completion response may require
reconciling the object through `Stat`.

An upload ID is not application authorization. Verify ownership on begin, sign,
list, complete, and abort routes. Browser deployments also need appropriate CORS
on the storage endpoint, including permission to send the required headers and
`Access-Control-Expose-Headers: ETag` so the browser can retain part validators.

No background cleanup worker is started. Local storage exposes explicit
`PruneMultipart(ctx, before)` for application-owned schedules, based on the last
accepted activity. Signing/listing do not extend retention. S3 applications use
explicit abort or bucket lifecycle rules for abandoned uploads.

## Driver verification

`storage/storagetest.Run(t, factory)` runs portable behavior tests, including real
signed HTTP transfers and multipart assembly. Each factory creates a store with
a reachable signing endpoint and registers its resource cleanup. The suite uses
random prefixes and removes only its own resources with fresh bounded contexts.

Run the framework checks with `make fmt`, `make test`, `make lint`, and
`go test -race ./...`. Driver modules run their own tests and reuse the shared
suite. The S3 driver also supports a live local RustFS endpoint from
`../start-test-services.sh`; no cloud account is needed. See its README for the
exact environment variables and test command.
