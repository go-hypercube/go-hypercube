# Developer workbench example

Choose a private `INSPECT_ACCESS_KEY` of at least 16 characters in your environment, then:

```sh
go run ./examples/inspect
```

The example listens on `127.0.0.1:8080`. Request `/example/`, then inspect
`/inspect/` using HTTP Basic credentials: user `developer`, password from
`INSPECT_ACCESS_KEY`. If your browser does not offer a prompt on a forbidden
response, use its HTTP authentication tooling or an authenticated HTTP client.
For an application dashboard, use your existing session authentication callback.

Optional persistent history requires an explicit migration:

```sh
go run ./examples/inspect -history /tmp/inspect-example.db -migrate-history
go run ./examples/inspect -history /tmp/inspect-example.db
```

The deliberately restrictive example redactor omits all captured free-form text.
Replace it with an application-specific policy before using real diagnostic data.
Previews remain disabled. Stop with Ctrl-C to drain requests and collection.
