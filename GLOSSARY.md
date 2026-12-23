# Nori

Nori manages and deploys containerized applications across one or more machines, without root.

## Language

### Infrastructure

**Rootless**:
The guarantee that everything Nori runs, including the **Apps** it manages, runs as an unprivileged user. Root is used only once, to prepare a **Machine**.
_Avoid_: Unprivileged mode, non-root mode

**Server**:
The central Nori process that people and tools talk to, and that every **Agent** connects to.
_Avoid_: Control plane, master, panel, dashboard

**Machine**:
A Linux host, physical or virtual, whose containers are managed by Nori. One that will not come back can be forgotten: its **Apps** and **Volumes** leave their **Projects**, and nothing changes on it.
_Avoid_: Server, node, host, VPS

**Agent**:
The Nori process that runs on a **Machine** and manages the containers of that **Machine**. It never means an AI agent, which is just a holder of an **Access Token**.
_Avoid_: Worker, daemon, node

**Builder**:
A **Machine** chosen to build the images of a **Project**. Any **Machine** can be a **Builder**, including the one where the **App** runs.
_Avoid_: Build server, runner, CI

**Runtime**:
The container engine a **Machine** uses to run containers. It is always Podman.
_Avoid_: Engine, language runtime (Node.js, Go and Python are not **Runtimes**)

**Gateway**:
The public entry point of a **Machine**. It routes each request to an **App** by its host name and answers everything else as not found.
_Avoid_: Proxy, ingress, load balancer, edge

### Applications

**Project**:
A group of **Apps** that belong together, on one or more **Machines**. It is the boundary for private networking, for isolation and for **Permissions**.
_Avoid_: Stack, environment, workspace, namespace

**App**:
One image running as one container on one chosen **Machine**. A website with an API, a worker and a database is one **Project** with several **Apps**.
_Avoid_: Service, application, container, resource

**Job**:
An **App** that runs until it ends, such as the migration of a database, instead of all the time.
_Avoid_: Task, one-off, cron

**Revision**:
The whole configuration of an **App** at one moment, which has a number and never changes. Each change that stays makes a new one, even if the **App** does not work with it. One that Nori undid makes none.
_Avoid_: Version (that is the one of an image), release, deployment

**Operation**:
One action of Nori on an **App**, such as creating it, the deletion of a **Volume** or of a **Project**, or an **Import**. It has an ID, goes on when nobody watches it, and ends with a result. The result is unknown while the server cannot ask the **Machine**, and abandoned if nobody will ever know it.
_Avoid_: Task, deployment

**Part**:
What an **Operation** that covers several **Machines** or **Apps** does on one of them, or what an **Import** does for one **App**. The first one of an **Import** downloads every image. Each one ends separately, and the result of the **Operation** combines theirs.
_Avoid_: Step (those follow one another on one **Machine**), subtask

**Plan**:
What an **Import** would create, with everything that Nori decided and everything that stops it. Making one creates nothing.
_Avoid_: Preview, dry run, diff

**Import**:
The **Operation** that creates a new **Project** from a Compose file, exactly as its **Plan** shows it. The Compose file has no role after it.
_Avoid_: Deploy, stack, sync

**Config File**:
A text file that belongs to an **App**, which can read it but not change it.
_Avoid_: Bind mount, config map

**Secret**:
A value that belongs to a **Project** and that its **Apps** use by name, such as a password. Once it is stored, Nori never shows it again.
_Avoid_: Environment variable, credential

**Outdated**:
The state of an **App** whose next start uses an older value of a **Secret** than its **Project** has, because the new one did not reach it. Applying the **App** again gives it the new value. It is not **Drift**, because the **App** is as Nori recorded it.
_Avoid_: Stale, out of sync

**Registry Credential**:
What a **Project** uses to download images from a private registry. No **App** can read it.
_Avoid_: Secret (**Apps** can use those), registry login

**Volume**:
Data that outlives the containers that use it. It belongs to a **Project**, is on one **Machine**, and stays when an **App** is removed.
_Avoid_: Disk, storage, mount

**Unmanaged Container**:
A container on a **Machine** that belongs to the `nori` user but that Nori does not manage, because Nori did not create it, or because the **Machine** was forgotten and joined again. It is visible but never changed by Nori, unless it has a name that Nori reserves for its **Apps**, `nori-app-<id>`. Containers of root or of other users cannot be seen at all, because Nori is **Rootless**.
_Avoid_: External container, orphan

**Drift**:
The state of an **App** that does not match what Nori recorded, because someone changed it outside Nori, or because an **Operation** ended as abandoned. Nori reports it and never corrects it on its own.
_Avoid_: Out of sync, divergence

### Access

**Permission**:
One of three fixed levels, `read`, `operate` or `admin`, granted over the whole installation or over specific **Projects**.
_Avoid_: Role, scope, policy

**Access Token**:
A credential that lets a tool, script or AI act on behalf of the user who created it, limited by its own **Permission**.
_Avoid_: API key, service account, bot

**Join Token**:
A single-use credential that lets the **Agent** of a new **Machine** connect to the **Server** for the first time.
_Avoid_: Access Token (a different credential), enrollment key

**Audit Log**:
The permanent record of who did what, and when, across all **Machines**, including attempts that were denied. The attempts of someone that the **Server** does not accept share one entry per hour after the first, which says how many there were.
_Avoid_: Activity feed, history, application logs
