# Issue 51 rollout

The cache API and its drivers are staged so every intermediate revision compiles.
The prepared branches are local; publish each referenced commit before consumers
select it. The dependency sequence is acyclic:

| Stage | Repository / branch | Commit |
| --- | --- | --- |
| 1. Additive Locker/Lock contract | go-hypercube, feat/cache-lock-contract | 0a6413ff4ac695022f7e31209ff2225a6ff29b28 |
| 2. Memory implementation | hypercube-cache-memory, feat/issue-51-cache-locks | 109ab130bb5f3d88554aa6a66dfa59975cd8de54 |
| 2. Redis implementation | hypercube-cache-redis, feat/cache-lock-driver | b72084b96ae6d27f02c70ad2f01c2c0e043edbbf |
| 2. Valkey implementation | hypercube-cache-valkey, feat/cache-lock-driver | 381f789e34a92afded9c36abe8177b0fdf7285c8 |
| 2. SQL implementation | hypercube-cache-sql, feat/cache-lock-driver | a5a8288e097dbcc7c50c7ca5d35d96991d37c30b |
| 3. Mandatory Cache.Lock and scheduler | go-hypercube, feat/cache-lock-scheduler | 73448bf71c2b156f0f53281b9a59eedcd3c1d5e5 |
| 4. Redis process tests | hypercube-cache-redis, feat/issue-51-cache-locks | 9623721b7ef93d7d77e8b0a1630444c952e4fe87 |
| 4. Valkey process tests | hypercube-cache-valkey, feat/issue-51-cache-locks | c4cba85ee444b159dd90cd6b9bec511d283e9507 |
| 4. SQL process tests | hypercube-cache-sql, feat/issue-51-cache-locks | 95f8378071337647902700fc9bb4542ea77647d9 |
| 5. Aggregate CI pins and this guide | go-hypercube, feat/issue-51-cache-locks | branch tip |

Each row can be reviewed as a stacked PR against the preceding stage in its
repository. After that stage merges, retarget the next PR to main. Do not combine
all stages into mutually dependent final driver/framework PRs. The framework's
mandatory API module depends on the additive memory implementation; driver process
commits select the scheduler stage; final aggregate CI selects those process
commits. No driver needs the final aggregate CI revision.

Before publishing a stage, run the repository's required checks and consult
[local CI instructions](local-ci.md). Cache integration CI requires all four
drivers against the checked-out framework. Redis and Valkey process tests run on
real services. PostgreSQL and MySQL run SQL conformance, delayed acquisition, and
independent-process ownership/scheduler tests. SQLite runs deterministic regular
conformance against independent file-backed pools.

The cache-lock changes do not modify queue delivery leases or visibility renewal.
A scheduler lock covers callback execution or enqueueing only. Application jobs
may explicitly acquire business-resource locks through their existing Cache.

Local verification used a disposable file Go module proxy made from exact Git
archives for staged, unpublished module versions. Their go.sum values identify
those exact archives; remote builds require publishing the referenced commits.
This setup proves local compatibility, not remote publication or review approval.

The broad framework SQLHistory test requires databases without existing framework
history. Shared local databases contained history, so an isolated PostgreSQL
database was used and removed after testing. Creating an isolated MySQL database
was unavailable under the local service grants; broad MySQL history coverage
remains unverified. All affected MySQL cache-lock suites and process tests ran
against the configured shared service without erasing existing history.
