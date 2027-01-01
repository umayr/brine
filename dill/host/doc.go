// Package host runs ordinary Dill deployments on the machine it runs on, for
// long-lived programs such as an agent. It evaluates a project, returns what
// would change, applies exactly that, and keeps a journal that answers what
// happened after the caller, or this process, has gone away.
//
// # Review, then apply
//
// [Host.Plan] changes nothing. It returns field-level changes and a digest of
// what was reviewed. [Host.Apply] takes the same [Request], that digest and a
// request ID chosen by the caller. It takes the stack's lock, plans again, and
// refuses with [ReasonReviewChanged] unless the digest still matches. The request
// is in the journal before any of that, and so before the first change to the
// engine.
//
// The digest is keyed with a key kept in the state folder, so it cannot be used
// to guess a value from outside the host. It covers the request, the evaluated
// configuration including variable values, the content of every secret file the
// request mounts, and the live state of the resources it would touch. It is
// opaque and only comparable on the state folder that produced it.
//
// The digest includes the engine's ID, so a review of one engine cannot be
// applied to another.
//
// It does not cover what a pull brings in. Plan never pulls; when Apply pulls
// an image whose tag has moved, it deploys the new image. The record shows
// which image ran: see [ResourceResult.ImageID]. It does cover the local image
// of each service a container is created for, so a tag that another pull or
// build moves between Plan and Apply is [ReasonReviewChanged]. [Plan.Images]
// lists what the recipe runs. A digest made by an earlier version of Dill is
// stale once.
//
// # Running recorded images
//
// An Up with [Request.Images] goes back to, or on to, images recorded from an
// earlier one. Each value is a whole image ID, as [ResourceResult.ImageID] gave it for a service or a job. Every
// service the Up deploys
// needs one, and every hook job it runs one in [Request.JobImages]. Nothing is
// pulled, and Plan and Apply refuse with [ReasonImageUnavailable], before any
// change, when an image is not on the engine; Detail names all that are not.
// An ID recorded on one engine means nothing on another.
//
// The containers are created from the IDs. The recipe's references are still
// what is recorded on them, so the next Up without Images shows an image
// difference unless the reference names the same image by then. Only images
// are recorded ones: volumes and secret files are as they are now, variables
// are those of the Recipe, and hook jobs of an older recipe run again against
// data a newer one may have changed.
//
// With [Options.KeepImages] above zero, an Apply tags the image of each
// container it is about to replace or remove, before it changes any container,
// if that container was running and healthy, or had completed as a one-shot
// service. Each tag is a result of kind [Image] with [VerbKeep]. An image that
// is no longer on the engine is not tagged, and the container's result says so.
// With Docker's containerd image store that is what happens to an image rebuilt
// on the engine under the same tag: it is gone before Dill can keep it. One
// that a pull or a tag moved away from stays.
// After success, tags beyond the limit for a service are removed, oldest first,
// never that of the image that runs or of the one just replaced; a pruned
// service loses all of its tags. When [Request.Rollback] puts the previous
// containers back, the tags made for them are removed, except one that is its
// image's last name: the engine keeps that of an image in use, and the result
// says so. A failure otherwise, or an unknown outcome, removes nothing. Teardown, and dill's own teardown, drop
// the stack's tags; stop, down and rm keep them. The tags are under
// localhost/dill-kept/ and are removed by name, never forced.
//
// # Saving data before an update
//
// A service may declare a snapshot block: a command, run in a container, that
// saves its data. An Up runs it when it is about to replace the service's container on another image, or creates it
// again on an image other than the one the data was last run with. It saves
// only: what was saved goes back when a request asks for it, see "Restoring a
// snapshot".
//
// [Plan.Snapshots] has a step for every service with a block that the Up
// creates or replaces, and Digest covers them. The [Result] of its Apply has a
// resource of kind [Snapshot] for each, named for the service until a save
// starts and by its ID from then:
//
//	what happened                   Plan                 Result
//	no block, or not replaced       no step              no resource
//	same image, or none recorded    [SnapshotNotNeeded]  [ResourceNotNeeded]
//	named in SkipSnapshots          [SnapshotSkip]       [ResourceSkipped]
//	saved                           [SnapshotSave]       [ResourceDone]
//	image did not change after all  [SnapshotSave]       [ResourceNotNeeded]
//	save did not succeed            [SnapshotSave]       [ResourceFailed] or [ResourceUnknown], [ReasonSnapshotFailed]
//	never reached                   [SnapshotSave]       [ResourceNotAttempted]
//
// A save is planned whenever one may run, as for an image still to be pulled or
// with pullPolicy "always". The save runs at the service's turn, before its
// beforeUp jobs. The service is stopped for it unless saveWhile is "running";
// a service saved while running that is not running is a failed
// [CheckSnapshot]. Only the service itself is stopped: SharedWith names the
// other running containers that mount the same volumes. Saves of different
// services are not of one moment.
//
// A save that fails, times out, is cancelled, or cannot be recorded leaves the
// service on its old container, started again if it was stopped, and the
// request fails with [ReasonSnapshotFailed], as with a failed job. If the
// snapshot's container cannot be confirmed stopped, the service stays down, the
// outcome is unknown and the stack is blocked until [Host.Acknowledge]: stop
// the dill-snapshot- container before starting the service.
//
// The same container can be left running by a killed process. The next save of
// the service stops it. Everything else of Dill's that would start the service,
// Up, Start, Restart, Recover and the dill command, refuses while it runs and
// names it: let it finish or stop it with the engine, then try again, or
// acknowledge the request.
//
// What a save left behind is settled by the next Up, Start, Restart or Recover
// that puts a container back, for every service it starts or replaces, whether
// or not the recipe still gives it a snapshot block. An Up of a service without
// one cannot save, so there a leftover of an unacknowledged request is a failed
// [CheckSnapshot]. Once the request that left it is acknowledged with
// [Host.Acknowledge], a running snapshot container is stopped.
//
// The request's Timeout bounds a save too; the block's timeout does not extend
// it. A plan says so, with an unknown [CheckSnapshot], when the block allows
// longer. A restore is not bounded by it, nor is its safety save: each command
// may run for the block's timeout, or six hours when it has none, and the
// request's Timeout stands still until the restore is over.
//
// Request.SkipSnapshots replaces the named services without saving. A keep
// limit marks older saved snapshots [SnapshotExpired]; the newest saved
// one never is, nor one the request restores. Safety snapshots are counted by
// themselves. Records are in the state folder, one file for a stack on an
// engine, and no removal deletes them. They hold no output or values.
//
// # Saving data by itself
//
// [Save] saves the data of every service that has a snapshot block, or of those
// named in Request.Services, and changes nothing else. It takes Stack, Recipe,
// Services and RemoveSnapshots; every other field is refused. Its snapshots are
// [SnapshotScheduled], counted by themselves, and are restored as any other.
//
// A service is saved with the image its container has, which is never created
// again or pulled; the block's own image may be pulled, before anything stops.
// One without a container is [SnapshotNotNeeded]. [Plan.Changes] has each
// container, with [VerbRestart] when it is stopped for its save. The services
// are saved one at a time, in name order, and one that was stopped is started
// again before the next is stopped. One that was not running is left so. What
// depends on a service is not stopped.
//
// What refuses an Up's save refuses a Save: a container that is not the
// stack's, a moving stack, data left unknown by a restore, an earlier snapshot
// container that cannot be stopped. It also refuses to stop what Start would
// not start, such as a privileged service, and a service whose network another
// running one uses.
//
// A save that fails leaves the others to be saved, if its service is back. The
// outcome is then failed, and the resources say which saves were made. Nothing
// more starts after a save whose end is not known or whose container may still
// be writing, which makes the outcome unknown, or after a service that is not
// confirmed running again. A cancel does not end the save at hand: it runs to
// its end, its service is started, and nothing more starts. Each save may run
// for its block's timeout, or five minutes when it has none. After success,
// expiry and RemoveSnapshots are as after an Up.
//
// # Removing images by hand
//
// [Host.KeptImages] names what Dill keeps. For that it notes, in the state
// folder, every image a stack's recipes name: services, jobs and snapshot
// commands, of the last Up of the whole stack that succeeded and of every
// recipe evaluated since. A program removes one image at a time under
// [Host.HoldImages]; an Apply that arrives then waits, within its context, for
// that one image.
//
// # Images of snapshots
//
// The image of each saved snapshot, safety ones included, stays on the engine
// while the snapshot is saved, whatever [Options.KeepImages] says, so that it
// can be restored. Before a save's command runs, its image is tagged
// localhost/dill-snapshot/STACK/SERVICE:ID, where ID is the snapshot's and
// STACK and SERVICE are the first 16 hex digits of the SHA-256 of the names. A
// save whose image cannot be tagged fails. One whose image is already gone from
// the engine succeeds, and its Detail says that it cannot be restored. A save
// that is unknown keeps its tag. The tag is removed, never forced, when the
// save fails or the snapshot expires; one left behind goes after a later
// successful Up, Stop, Down or Teardown of the stack. A tag Dill has no record of, as after the state
// folder is lost, is never removed. An expired snapshot can still be restored
// only while its image is on the engine by other means.
//
// Down, rm and teardown keep these tags, as they keep volumes and records.
// Teardown, and dill's own, still untag the recipe's image.
//
// The images use disk space. List them with:
//
//	docker images | grep localhost/dill-snapshot/
//
// (or podman images). Once a stack is gone for good, remove its tags by name:
//
//	printf %s STACKNAME | shasum -a 256 | cut -c1-16
//	docker rmi localhost/dill-snapshot/STACK/SERVICE:ID
//
// The dill command has nowhere to record a save: up refuses to replace such a
// service on another image unless --skip-snapshots names it. It does not know
// what a removed service last ran: after down, it replaces without a save.
//
// # Removing stored snapshots
//
// A snapshot block may have a remove command. An Up or a [Save] with
// Request.RemoveSnapshots that succeeds deletes the stored copies of expired snapshots, and nothing deletes one outside such a
// request. It cannot be undone. [Plan.Removals] has an entry for each service
// that can remove, with what this request removes and, when nothing can be,
// why. The digest covers that list, so a snapshot that ages past its limit
// between Plan and Apply makes the request [ReasonReviewChanged]: plan again.
// An automatic update that does not set the field removes nothing.
//
// Only an expired snapshot of a service the request deploys or saves is removed, never
// the newest saved one of its kind, or one a restore may need. Nothing of a service is removed while a
// restore has marked its data. At most 10 go in a request, those never tried
// first, oldest first, then the ones to try again.
//
// A command that finds nothing reports the copy gone, so it has to be looking
// in the right place. Each save notes a keyed fingerprint of its block's mounts
// (type, source, target and a volume's driver options) and environment, and a
// snapshot is removed only while the block's are the same. One saved with
// others, or with none noted, is never removed, and Plan.Removals says so. A place named only in the command's text is not in the
// fingerprint: do not change it there. Where the copies are on storage that has
// to be mounted, give that mount expect (a StorageMarker): the marker is read
// before the command runs, and without it nothing is removed. Without it, an
// unmounted share looks like copies that are already gone.
//
// The remove command runs as a save does, with DILL_SNAPSHOT_OPERATION
// remove, while the service runs on. Each volume the service mounts is mounted read-only, as
// is each bind at, above or below one of its binds, and each volume Dill can
// tell is one of these under another name: by the options of its driver and by
// where the engine keeps it. Network shares are compared by folder alone, the
// same, above or below, whatever their server, protocol and options, so a share
// that only looks like the service's is mounted read-only too. So copies kept in the service's own volume cannot
// be removed. The command is to exit 0 only when nothing of the ID is left,
// also when it was already gone, and to touch no other ID.
//
// What read-only does not protect:
//
//   - a symlink, a bind mount made on the engine's host, or a path that differs
//     only in case, which make two names Dill cannot tell are one place;
//   - anonymous volumes and volumes other services mount;
//   - a Unix socket in a read-only mount: the command can still connect, and
//     reach a database through it;
//   - a filesystem mounted below a read-only one. Docker on Linux 5.12
//     and later makes the whole tree read-only; on an older one it does not. Podman
//     leaves what is mounted below writable, and its API takes no recursive
//     read-only. Dill on the same Linux machine as Podman does not run the
//     command when it sees such a mount; elsewhere it cannot see one.
//
// Removals run one at a time under the stack's lock, for no longer together
// than the request's Timeout, then the time to stop a command. A failure or
// unknown end stops the removals of that service, and a cancel or the Timeout
// those of all; the rest stay expired. None of this fails the request: each
// snapshot has its own resource, with [VerbRemove].
//
//	removed                                  [SnapshotRemoved]       [ResourceDone]
//	the command never started                as before               [ResourceKept]
//	not tried                                as before               [ResourceKept]
//	failed, timed out or cancelled           [SnapshotRemoveFailed]  [ResourceFailed]
//	may still be running                     [SnapshotRemoveUnknown] [ResourceUnknown]
//
// A snapshot whose removal was started, or about to start, cannot be restored.
// Unless it is removed, a later request lists it again, as a Retry. A removal
// that may still be running leaves nothing to acknowledge: the next request
// that removes, saves or restores the service settles it, before it changes
// anything. It tells the command to stop, and does nothing with the service's
// snapshots until the container is removed. A save or restore that cannot
// settle it is declined.
//
// A leftover removal does not hold back Start, Restart, or an Up that saves
// nothing: its command cannot write the service's data.
//
// A killed process leaves the whole request unknown, as at any step, and the
// stack blocked until it is acknowledged.
//
// # Restoring a snapshot
//
// An Up with Request.Restore, naming a service and a [SnapshotRecord.ID], puts a
// saved or expired snapshot back. Nothing else restores, and a run is never repeated. The block needs a restore command.
// Images must give the service the record's ImageID. Rollback, NoDeps and
// shared network namespaces are refused, and so is a service with anonymous
// volumes, or whose volumes a container that keeps running mounts.
//
// The current data is saved first, a [SnapshotSafety] snapshot, unless
// SkipSnapshots names the service: a save that fails changes nothing. Then the
// service is marked, what depends on it and the service are stopped, its
// container is removed, and the command runs, with DILL_SNAPSHOT_OPERATION
// restore. After it succeeds the service is created on the image and the mark
// removed. [Plan.Snapshots] has the safety save and the restore as two steps,
// with the snapshot's time and image: what was written after that time is lost.
//
// Only a command that succeeded, or one proven never to have started, leaves the
// data known. After any other end, a timeout, a cancel or a killed process
// included, the data is unknown. Up, Start, Restart, Recover and the dill command
// then refuse the service, with [ReasonDataUnknown] and [Plan.DataUnknown] or
// [Error.DataUnknown]. Stop and the removals work. There are three ways on:
//
//   - restore the same snapshot again, which saves nothing first;
//   - restore the safety snapshot of the first attempt;
//   - name the service in Request.AcceptData, on an Up or a Start, to run it on
//     the data as it is.
//
// None of these is done while the earlier run may still be going: its container
// has to be gone, or its request acknowledged, after which it is told to stop.
// [Host.Acknowledge] never accepts data.
//
// If the command succeeded and the service was created before the request was
// interrupted, the container may have written since: only AcceptData goes on,
// and a Start is the way, since an Up would run the recipe's image. The same
// holds when only the mark is left and the service has a container: without a
// record of the restore, what the container wrote cannot be ruled out.
//
// The mark is an empty volume on the engine, named as the snapshot container,
// so the dill command sees it; the records hold it too, in case the volume is
// pruned. It is not one of the stack's volumes, and teardown leaves it. The dill
// command cannot restore or accept.
//
// The mark belongs to the stack's name on the engine. Removing the stack, or its
// volumes by hand, leaves it, and a stack made again under the name has it: a
// restore or AcceptData works in its first Up.
//
// # Checks
//
// The [Plan] of an Up holds what Dill looked at besides the changes, in
// [Plan.Checks]. A check that fails is not
// an error of Plan. Apply runs them again under the locks, before it pulls or
// changes anything, and declines a [CheckFail] with [ReasonCheckFailed].
// [CheckUnknown] and [CheckDeferred] never decline. Checks are not part of the
// digest, so a port freed after the review does not make the review stale. A
// port or path can still be taken between the check and the start.
//
// [CheckPort] is made for each published port of a service that Up creates,
// recreates, starts or restarts. It fails when a container Up neither
// recreates nor removes publishes it. Other processes are seen only on Linux,
// outside a container, when the engine reports this machine's hostname and
// kernel; elsewhere a port no container publishes is unknown. Listeners the
// engine holds for a container Up replaces are left out, and a UDP socket is
// never more than unknown.
//
// [CheckBindSource] is made for the binds of those services and of the hook
// jobs Up runs. Dill knows the engine sees a path only inside the folder
// relative sources resolve against ([Recipe.BindRoot], or [Recipe.Root]
// without it): there a missing source fails, as does a file where the project
// has a folder or the reverse. What ShipBinds makes passes, but an empty folder
// it has yet to make is unknown: the path may be mistyped. Any other source is
// unknown when missing, and also when present. A job run has this check for the
// binds of the jobs it runs; it never fails there, and declines nothing.
//
// [CheckData] is made for a service that Up creates, recreates, starts or
// restarts when a running container of a Compose project writes to a volume or
// bind source the service would write to. With the same service name it is a
// failure. With another name a volume is unknown, as the service may be renamed
// or the volume shared on purpose, and a bind source is not reported. A bind of
// a system folder such as /etc is left out.
//
// [CheckStorage] is made for each bind with `expect`, and each mount of a volume
// declared with it, of the services Up creates or recreates, their snapshot
// blocks and the hook jobs. It is about which storage is mounted, not whether a
// path is there. Only the engine sees that, so Plan reports it as deferred.
// Apply creates a container, never started, with those mounts, after the pulls
// and before it changes anything, files included, and reads the marker file from
// it. A file that is missing, different or cannot be read declines with
// [ReasonCheckFailed]. Apply looks again right before the containers change; what
// fails then is an [OutcomeFailed] that touched no container. A copy of the storage
// has the same marker: it shows what is mounted, not the device.
//
// Start and Restart look for the storage of what they start, and of what that
// depends on, under the locks and before anything stops, and decline the same way.
// Their Plan does not mention it.
//
// A container that Up creates also has the marker file of each such storage mounted
// read-only under /.dill/storage, and those of the services it depends on. So the
// engine itself refuses to start it, after a reboot too, while the file is not
// there: it looks for the file, not at the ID in it. The engine does not try again
// when the storage arrives; [Host.Storage] tells when it has, and a Start does the
// rest. No digest, hash or plan holds these mounts. A stack with a privileged
// service or a networkOwner has none, as Start refuses it. Nor has a volume on
// Podman before 5.4, which cannot mount one file of it. Nothing is looked at while a
// container runs.
//
// [CheckBoot] is made once, for the services with restart policy unless-stopped, on
// a Podman that starts only always after a reboot. The engine says which it does.
//
// A recipe that needs what the engine lacks is refused by Plan and Apply with
// [ReasonEngineError], as it always was, and is in no Plan.Checks: find the
// limits, with IDs such as [CheckDevices], in [Error.Checks].
//
// # Request IDs and the journal
//
// Apply records its request ID before it does anything else, so one that was
// declined has used up its ID. The same ID never runs twice: repeating it
// returns what is recorded, and using it for a different request is refused
// with [ReasonRequestIDReused]. IDs and outcomes are kept for the life of the
// state folder. The resources of a resolved request are dropped once its stack
// has 20 newer ones; an unresolved request keeps them.
//
// If a caller cannot tell whether a request arrived, [Host.Status] looks it up,
// and [Host.Fence] makes sure an ID Dill has not seen can never run.
//
// [Result.Steps] is what a request did and when, in the order the steps ended.
// While Apply runs, Status has them as they are now, the present one last. The
// journal gets them with the writes it makes anyway, so after a crash the step
// it last knew of is [StepUnknown]. What a failed container last wrote is in no
// record: [Host.FailedOutput] has it for a while.
//
// # Locks
//
// Apply holds one lock per stack, so different stacks can deploy at once. It
// does not wait: a held lock is declined with [ReasonStackBusy]. The lock and
// the journal live in [Options.StateDir].
//
// [Open] leaves a state marker on the engine that names StateDir. While it is
// there, the dill commands that change a stack (up, down, teardown, stop, start,
// restart, rm and job) take the same stack lock before their first change,
// waiting while Apply holds it, and refuse when they cannot open StateDir as
// its owner. They do not refuse a stack an unknown outcome blocks; they warn.
// Apply leaves the marker again before it takes the stack's lock, so a removed
// marker comes back at the next Open or Apply; until then the CLI runs without
// the lock. An engine that refuses the marker declines Apply with
// [ReasonEngineUnavailable].
//
// On Docker, Apply also holds the locks the qualified operation journal of the
// same daemon takes for the stack, and declines a stack where that journal has
// an operation that needs inspection. The ordinary dill commands do not take
// those.
//
// Apply also holds the stack's secrets lock, taken last, from before it reads
// the secret files until it has recorded its outcome, whether or not the
// stack declares secrets. Writing and removing secret files take only that
// lock. It names no engine, so two engines cannot deploy the same stack name
// from one state folder at the same time; the second is declined with
// [ReasonStackBusy].
//
// The secrets lock coordinates only those that share the state folder, so use
// one state folder for one SecretsDir. The dill secrets command and other
// writers do not take it. Docker and Podman stacks of the same name on one
// machine share their secret files.
//
// A state folder opened against a different engine keeps its records readable
// by ID. An unknown outcome still blocks its stack on the engine it happened
// on, which [Result.EngineID] names.
//
// # What Apply does
//
// Apply refuses before its first change if the request, the locks, the second
// plan or the images do not allow it, and records that as declined. The second
// plan is made under the locks and must give the digest of the review. Images
// are then pulled, as dill up pulls them, and a declined or cancelled request
// may leave pulled images behind. Just before the first change the containers
// are read again and must be as they were reviewed; a tag that moved is not a
// difference, since a container keeps its own image ID.
//
// From the moment the request is recorded, [Host.Status] reports it as running,
// before anything has changed. Once it runs, the record is rewritten as each
// resource finishes. The record holds every resource of the plan, is at most 4
// MiB, and is kept for the life of the state folder.
//
// Apply acts only on the containers it read before its first change, by ID. A
// container that took a name since is refused. An image tag that moved after the
// pulls fails the service before its old container is stopped, and the old one
// keeps running.
//
// A request whose [Request.Timeout] is zero waits five minutes for health and
// jobs, as the dill command does. Pulling an image does not count against it: a
// slow line must not fail a first deployment. Each pull has the longer of
// Request.Timeout and one hour, so that a registry that hangs does not hold the
// stack's lock for ever.
//
// # Rollback
//
// With [Request.Rollback], Up renames each container it replaces instead of
// removing it, and removes them once every service is ready. If a service
// fails, the timeout passes or the caller cancels, the new containers are
// removed and the previous ones put back, also after a cancel, which otherwise
// leaves containers as they are. The outcome says why the update ended, and
// [ResourceRestored] what is back. Data the new version wrote stays. If a
// previous container cannot be put back, the outcome is unknown, and those that
// are back are still [ResourceRestored]. Putting them back gets the time the
// recipe's stop grace periods and health checks add up to: at least two
// minutes, and beyond that at most the request's Timeout.
//
// The files [Recipe.ShipBinds] replaces go back with the containers. Before the
// first is written, the content, owner and mode of each file the Up replaces or
// removes is copied into the state folder, up to 64 MiB. A service whose bound
// file changes is then replaced instead of restarted, so that it can be put
// back. When the update fails, the previous files are back before a previous
// container starts, and a file the update created is removed; a file that
// something else changed meanwhile is left, and the outcome is unknown. Plan
// refuses the rollback, with a Detail that starts with [RollbackChangesFile],
// only where that cannot be done: a file that was deployed and is missing from
// the host, more content than is kept, or a service that cannot be replaced
// and put back.
//
// A process that is killed in such an update leaves the previous containers set
// aside. Plan and Apply of an Up then refuse the stack with
// [ReasonUpdateInterrupted] until a [Recover], or dill recover on the host, has
// settled it. Down and teardown of the whole stack remove them with the rest.
// It also leaves the files it kept, which refuse the stack in the same way even
// when no container was set aside yet. A [Recover] settles both as one version:
// with [RecoverPrevious] the kept files go back first, then the containers, and
// a container that was not set aside and runs is restarted; with
// [RecoverCurrent] the files stay as they are and what was kept is forgotten.
// Its Plan lists the files too. dill recover does not know the files, and
// refuses a stack that has some kept.
//
// [Recover] needs only Stack and [Request.Recover]: which containers to keep. It
// takes no recipe, and is planned, reviewed, journaled and locked as any other
// request; an unknown outcome of the killed one is acknowledged first. Its Plan
// lists, for each service, the previous container under the name it was set
// aside with and the one that replaced it, if there is one, with their IDs,
// images and creation times in [Change.Container]. No Changes means there is
// nothing to settle. The services are settled in the order of their names, and
// one that fails does not stop the rest; the same choice can be made again for
// what is left. A service the update created anew has no previous container
// and is left as it is. [Request.Timeout] bounds the whole.
//
// # Taking over running containers
//
// Containers Dill did not make can hold a stack's services: by a service's
// container name, or as a running container of the same service in the same
// Compose project. Without [Request.TakeOver], Plan and Apply of an Up refuse,
// and [Plan.Held] or [Error.Held] lists them, with why one cannot be taken
// over. With it, naming all of them by ID, the plan creates the services in
// their place and has a [VerbTakeOver] change for each.
//
// Apply looks at them again under the stack's lock, pulls and checks as for any
// Up, and only then switches their restart policy off, renames them
// NAME.dill-taken-over and stops them, in the reverse of the order they started
// in. It always rolls back: if a new container is not ready, or ends or is
// restarted within a few seconds, the new ones are removed and the old ones get
// back their names and restart policy, and those that ran are started. Nothing
// removes a volume, network or image.
//
// What is being taken over is written into the state folder before the first
// change. A process that was killed leaves the stack refused with
// [ReasonUpdateInterrupted] until a [Recover] settles it: [RecoverPrevious]
// puts the old containers back, [RecoverCurrent] keeps the new ones. The old
// ones of a take-over that succeeded stay, stopped: [Host.KeptContainers] lists
// them and [Host.RemoveKept] removes them. [Options.Own] keeps the program from
// taking over the container it runs in.
//
// # Relative bind mounts
//
// A relative bind source resolves against the entrypoint's directory, as the
// dill command resolves it. When [Recipe.Root] is a copy of the project made
// for one request, set [Recipe.BindRoot] to a folder that stays the same, such
// as the stack's own: sources then resolve against it, at the entrypoint's
// place inside Root, so a container keeps its folder from one request to the
// next and is not recreated for a new copy. Unless [Recipe.ShipBinds] is set,
// neither Plan nor Apply creates a folder or copies a file into it.
//
// Plan and Apply refuse with [ReasonDataLeftBehind], before any change, a
// container whose bind source would move from a path that holds something to
// one that is missing or an empty directory, and name both: move the data
// first. A source that ShipBinds is about to fill is not refused for that
// alone, but only while the old path holds nothing the shipment would not
// reproduce: an entry that is not among the shipped files, a link, or a file
// whose content differs from the shipped one is data, and is refused the same
// way. An identical copy of what is shipped passes. This looks at services only:
// a job's binds are not checked, because Dill's record of a job does not hold
// them.
//
// A job's mounts and secrets follow a service's rules. Each job container an
// operation runs is tried before its first change. A secret granted to a job and
// to a service is one file, so the grants must agree on uid, gid and mode.
//
// # Shipping bound files
//
// With [Recipe.ShipBinds], an Up puts the files its services bind relatively
// into BindRoot before it changes any container: a source that is a file or a
// folder of files in the project is copied, file by file, and one that is not in
// the project is a folder for data, made if it is missing (mode 0755, owned by
// the user Dill runs as). Plan lists each as a [File] or [Folder] change named
// by its path relative to BindRoot; Apply does them as its first change.
//
// A file is replaced only when it is missing, already equal, or still as Dill
// last wrote it (checked with keyed digests in the state folder, which never hold
// content). Any other difference, a link, or a path of the wrong kind refuses the
// request with [ReasonBindConflict] before anything is changed, naming the paths
// relative to BindRoot: move or delete the file. Files are written beside their
// place and renamed over it, so a running container still holds the old file; a
// service whose bound file was replaced is restarted after the copy and Plan shows
// that as a restart of it. Unchanged files restart nothing. A file that was
// shipped and is no longer in the project is removed, with [VerbRemove] and a
// restart of its services, only when it is inside a folder a service binds and
// is still as Dill wrote it; otherwise it stays, and Plan names it with
// [VerbKeep] and why. An Up with Services does that only for the files in the
// folders of the services it deploys, and says nothing of the others. Dill
// removes nothing else and never moves data. Down,
// Stop, Start, Restart and Teardown do not ship.
//
// Jobs' relative binds are shipped too: all of them for an Up of the whole
// stack, since a manual job runs later, and for one with Services those of the
// jobs that the chosen services' hooks reach, through afterJobs as well. A
// shipped file that changed restarts no service on a job's account and runs no
// job again. The Job action ships nothing: it uses what the last Up put there.
//
// # Outcomes
//
// An operation ends as succeeded, declined, cancelled, failed or unknown, see
// [Outcome]. An unknown outcome blocks its stack with [ReasonStackBlocked]
// until someone inspects the target and calls [Host.Acknowledge]. Dill never
// retries or replays an operation by itself.
//
// An operation whose process ended is interrupted. If it had reached its first
// change it is reported as unknown; before that, nothing was changed and it is
// reported as declined. Both carry [ReasonInterrupted]. A [JobStart] is failed
// instead of unknown, see "Starting a job".
//
// # Cancelling
//
// Cancelling the context of Apply stops the operation, not just the wait for
// it. A server must not pass a context that ends with the caller's connection.
//
// Before the first change, nothing is changed and the outcome is cancelled.
// After it, Dill starts no further step and does not roll back what already
// happened. Containers it created stay as they are, and stay after a failure
// too, [Request.Timeout] included, as with the dill command: the result names
// them by ID. Only [Request.Rollback] removes them. The next Up waits for one
// that is not ready and starts one that is stopped, although its plan finds
// nothing to change.
//
// A change that has started is seen through on a context the cancellation does
// not reach, with a deadline of two minutes, or, for stopping a container, its
// stop grace period (the longer of the old container's and the recipe's, ten
// seconds if neither is set) and two minutes more. A create is never left
// between its create and its start, nor one that goes between its stop and its
// removal. Waiting for health, for a job and for a pull ends at once.
//
// The outcome is cancelled if the result of every started step is known, and
// unknown otherwise. A removal that had nothing left to begin has succeeded. A
// cancelled result lists a container that was started but whose health was not
// checked as failed with that detail.
//
// # No answer
//
// A change to the engine that ends in a broken connection or a deadline, and
// not in the engine's reply, has no known result: the outcome is unknown, with
// [ReasonEngineUnavailable]. After the engine replies to a change with an
// error, Dill looks at the container and records what is there; if it cannot
// look, the outcome is unknown. A failed removal while rolling back is
// unknown too. Reads while waiting for health or a job are repeated
// until the request's timeout, counted from the first change, so that a restart
// of the engine in the middle of a wait is not an outcome; only when it does
// not come back in time is the outcome unknown. Reads made before the first
// change are bounded by the same timeout, counted from when they start, and
// end the request as declined with [ReasonEngineUnavailable]: an engine that
// accepts a connection and never answers does not hold the locks.
//
// # Stop, down, rm and teardown
//
// [Remove] and [Teardown] are the same kind of request as [Stop] and [Down], and
// everything below holds for them too, except where it says otherwise. Remove
// finds a whole stack by its labels without a recipe, as Stop and Down do;
// Teardown needs one, for the images. Remove takes away the containers that are
// not running, as dill rm does: a running one is left, kept in the result, and
// keeps the containers it depends on. It also removes the containers jobs left
// that are not running, for a whole stack. Teardown does what Down does and
// also removes the images of the recipe's services, each only if its tag still
// names the image that was reviewed, and [Request.ForceImageRemoval] lets it
// remove the recipe's tag of one that other tags name too. An image that a
// container uses stays, forced or not. It takes the whole stack, and runs no
// down hooks, as dill teardown does not.
//
// Teardown also removes the stack's own networks, the one named after the stack
// and those the recipe declares as managed, by ID and only while no container,
// running or stopped, is attached. One that is external in the recipe, or that
// Dill did not make for this stack, is kept.
//
// It keeps the stack's volumes, unless [Request.DeleteVolumes] asks for their
// data to be deleted. The plan then lists every volume the stack has or the
// recipe names, by engine name, each with [VerbRemove] or with [VerbKeep] and
// the reason in [Change.Detail], and the digest binds the list and what each
// was. A volume is removed only if its labels say Dill made it for this stack,
// it uses the local driver without options, no container of any kind has it,
// and the labels, creation time and driver read right before are those
// reviewed. External volumes, bind mounts, unlabelled volumes, Dill's state
// volumes and restore markers are never removed. Nor is a volume the snapshot
// commands alone mount, or, while snapshots are on record, one no service
// mounts. Removal is never forced. If any container of the stack could not be
// removed, no volume is. A volume that was to be removed and was not is kept,
// with the reason, and the outcome is failed; one the engine did not answer for
// is unknown.
//
// Stop, Down and Teardown refuse a stack whose containers a secret broker
// manages. [Request.AllowBrokerRemoval] lets one of them go ahead for a request;
// it is part of what the digest binds, reads no secret file, and a Down whose
// recipe has hooks is refused with it. Up, Start, Restart and Job never take it.
//
// Down, Remove, Teardown and an up with [Request.Prune] go by the networks the
// containers use now, whether or not the recipe still names either side: a
// consumer is removed before the owner of its network, and Remove keeps the
// owner of one that it leaves. A container that uses the network of one that is
// to be removed or replaced, and is not removed or replaced with it, declines
// the request before anything changes, with [ReasonOwnershipConflict] if it is
// not the stack's. So does a container whose network the engine cannot read.
//
// Found by labels, with no recipe, Remove knows of no other dependency edges:
// it removes a stopped dependency of a running service, unless that runs on its
// network. Nothing that runs is affected.
//
// [Stop] and [Down] stop, and for Down remove, the containers of a stack. Plan
// lists each by the ID it read, and Apply acts on those IDs only: a container
// that took a name since is not touched, and a changed set is declined with
// [ReasonReviewChanged]. Without a recipe, the stack is found by the labels
// Dill put on its containers; with one, [Request.Services] may name some.
//
// The order is the recipe's, dependents first. Whatever the recipe says, a
// container that shares the network of another is stopped before the one that
// owns it, as the engine reports it. A container whose stop or removal failed
// keeps the ones it depends on. After a step the engine did not answer, nothing
// else is changed and the outcome is unknown.
//
// Down of a whole stack also removes the job containers, and with them the
// outcomes they record, those of its own down hooks included once it has
// succeeded. It removes no network, volume or image, as dill down does not: the
// stack's networks are listed with [VerbKeep].
//
// Down runs the down hooks the stack's containers declare, as dill down does.
// The beforeDown jobs run first, before anything is stopped, and one that
// fails leaves the stack as it is. The afterDown jobs run once every service is
// removed, and one that fails is reported with the outcome failed and keeps the
// containers of jobs. The hooks are
// in [Plan.Hooks]. A down without a recipe runs no hooks, as dill down does not
// without a project; a stack whose containers declare them is declined then. A
// recipe whose hooks are not
// the ones applied, is declined with [ReasonInvalidRequest] ("supply applied
// project"), and a manual job that has not succeeded with [ReasonJobRequired].
// Stop and down take the stack's lock and the qualified journal's. Down takes
// the secrets lock too, when the recipe has jobs, for the jobs to check the
// secret files as dill job does; the others have no use for it.
//
// # Start and restart
//
// [Start] and [Restart] start, or stop and start, containers that exist; they
// create none, and a service without a container is refused: use up. They need
// a recipe, and act on the services named and what they depend on, or on only
// those named with [Request.NoDeps]. A service that is restarted, or started
// while it does not run, takes with it what runs in its network: the plan
// restarts those after it. With NoDeps the service whose network is shared has
// to run. As the dill command does, they refuse a container that carries a
// broker's secrets or needs privileges. A restart stops the containers it is
// about by their reviewed IDs, dependents first, and then starts all of them,
// dependencies first, waiting for health for [Request.Timeout]. If a stop
// fails, nothing is started. A health check a dependency needs but a container
// lacks is refused before anything is stopped. Unlike up, an unhealthy start
// removes nothing: the containers stay as they are, and the outcome is failed
// with [ReasonUnhealthy]. That reason means a container did not become ready:
// it is unhealthy, crash-looping, or exited and was not restarted. Detail says
// which.
//
// They take the stack's lock, the qualified journal's and the secrets lock, and
// check that the recipe's secret files are there, as the dill command does, but
// create no container and so mount none. Where the dill command gives one
// answer for a container that is missing or not its own, the host says which.
//
// # Job
//
// [Job] runs the job [Request.JobName], with the jobs it says run before it, as
// dill job does. It needs a recipe, and refuses Services, NoDeps and a Timeout:
// a job has its own. A manual job that comes before it has to have succeeded,
// and is kept in the plan, not run; the job that is named runs whether or not
// it is manual. A job that is still running is refused, and so is one whose
// last attempt has no known exit unless [Request.RetryJob] is set. A job with a
// run that has not ended is refused with [ReasonJobRunning], RetryJob or not,
// and a hook that would run it is refused as for a running job. A service in
// the job's dependsOn that is still starting is waited for, for as long as its
// health check can take to decide, as a [StepHealth]. One that is stopped,
// unhealthy or not ready in time ends the request with [ReasonUnhealthy], and the
// job is not attempted. The jobs'
// containers are retained, as for up. An unknown job is [ReasonInvalidRequest].
// The locks are those of start, and a job that exits non-zero is failed with
// [ReasonJobFailed].
//
// # Starting a job
//
// [JobStart] starts the job [Request.JobName] and returns, so that the stack is
// free while it runs. It takes what [Job] takes, and plans, locks and reviews as
// it does. It is refused with [ReasonJobRunning], with nothing changed, while the
// job or one that runs before it has a run that has not ended, or a container
// that runs.
//
// Apply makes the containers of those jobs, records a run of each as
// [JobRunWaiting], each for the one before it, and starts the first. The run of
// the named job has the request's ID; one of a job that runs before it is
// [JobRunAfterJob] and has an ID of its own. The result is succeeded once the
// runs are recorded, and the runs say what became of the start. A request that
// fails before that removes the containers it made.
//
// The services in the first job's dependsOn are looked at once. One that is
// still starting leaves the run waiting for it. One that is stopped or unhealthy
// fails it with [ReasonUnhealthy], a start that the engine refuses fails it with
// [ReasonEngineError], and the runs that wait for a failed one fail with
// [ReasonJobFailed]; none of those keeps a container. A start that the engine did
// not answer is told by the container. Apply waits for nothing:
// [Host.WatchJobs] does.
//
// No run is started before it is recorded, so the outcome is never unknown and an
// interrupted request is failed with [ReasonInterrupted]: it does not block its
// stack. A container it made and recorded no run for was never started. The next
// run of its job removes it and needs no [Request.RetryJob].
//
// [ApplyRequest.Cause] and [ApplyRequest.Actor] say why the named job was asked
// for and by whom, and go into its run.
//
// # Runs of jobs
//
// A [JobRunRecord] is a run that is started and then looked at, so that it does
// not hold its stack. A job of a hook or a check is part of its request and has
// none. [Host.JobRuns] lists what is kept of a job: the run that waits or runs,
// the last 20 that ended and the newest that failed, each with what it wrote in
// [Host.JobLog], which also reads that of a run that has not ended. When it last
// succeeded, and how long its last 20 successes ran, is kept apart from the
// runs. A run that ended stays as it ended.
//
// [Host.Jobs] lists a stack's jobs without its recipe: an [Up] that succeeds
// records which there are, and a [Down], [Remove] or [Teardown] of the whole
// stack forgets them. Their runs stay.
//
// A manual job may have a schedule. Dill checks it, notes it with the job and
// lists it as [JobStatus.Schedule], and starts nothing at its times: that is for
// the caller. It is no part of what a job is, so changing it runs and replaces
// nothing, and a plan names the job in [Plan.Jobs].
//
// A snapshot block may have a schedule too. Dill checks it, notes it with the
// last up and lists it in [JobList.Saves], and saves nothing at its times: the
// caller starts a [Save], naming in [Request.Services] the services that are
// due. Changing it saves and replaces nothing, and a plan names the service in
// [Plan.SaveSchedules].
//
// They live in [Options.StateDir], under a lock of their own that is held only
// while they are read and written, and taken after the stack's where both are.
// Records that cannot be read are [ReasonStateUnavailable], and are not written
// over. A log of which Dill does not know every secret value is not kept, and
// the run says [JobLogUnavailable].
//
// # Watching runs
//
// [Host.WatchJobs] brings the runs in the records of the host's engine to their
// end, until its context ends. One works on a state folder and engine at a time.
// A program that starts jobs keeps it running: without one a run stays as it
// is, and a container runs on past its timeout. What ended meanwhile is read
// from its container later. The watcher reads the records again when this Host
// starts or stops a run, and every 30 seconds. Records it cannot read it logs
// and leaves. While the engine does not answer it changes no run.
//
// A waiting run starts once the run before it has succeeded and its services are
// ready. For the start the watcher takes the stack's lock without waiting, and
// while the stack is busy, blocked or moving the run waits. One that waits
// longer for a service than its health check can take to decide, counted from
// when it could first have started, fails with [ReasonUnhealthy].
//
// How a run ended is read from its container, by the engine's own times. One
// that ran as long as its timeout failed with [ReasonTimeout]; any other by the
// job's successful exit codes, and with [ReasonOutOfMemory] or [ReasonExited].
// A container that is gone, or whose end the engine lost, is [JobRunUnknown]. At
// the timeout the container is stopped. A failed attempt with attempts left
// starts the same container again, and the run waits until it has. The runs
// after one that did not succeed fail with [ReasonJobFailed], or are stopped as
// it was. [Host.StopJobRun] stops a run that waits or runs.
//
// The log of all attempts, at most its last 5000 lines, is kept before the end
// is recorded. To remove the known values from it the records say where they
// are, never what they are: the variables the recipe set, the places of other
// known values in the container's environment and command, and the job's secret
// files, which are read again. So a secret file that was replaced while the job
// ran no longer says what the job was given, and that value is not removed.
//
// # Runs in the way of a request
//
// A request that changes a stack would take from under a run what it works with.
// A run that has not ended is taken together with those that follow it, and they
// are in the way when the request, for any of them:
//
//   - replaces, stops, restarts, removes, takes over or restores the data of a
//     service the run needs, or of one that shares a volume or folder with it
//     that at least one of the two can write. Folders are compared by their
//     paths, and one inside another is shared;
//   - removes or recreates a network or volume the run's container uses;
//   - writes or removes a shipped file or folder that the container binds;
//   - runs the same job in a hook;
//   - removes the job's own container, as a [Down] of the whole stack does;
//   - is a [Teardown] or [Remove], which every run of the stack is in the way of.
//
// A [Save] counts for the services it stops, and nothing for what is started and
// did not run. Both sides are read from the engine, except which services the
// job depends on. A container that is gone uses nothing, and what the engine
// does not say fails the request.
//
// [Plan.Runs] names them. It is no part of the Digest, as runs come and go. What
// a request does with one follows from the job's onDeploy, as it was when the
// run was started, and of a chain's runs that have not ended the strictest:
//
//   - "restart": it is stopped;
//   - "ask", the default: it is stopped if [ApplyRequest.StopRuns] has the ID
//     from [PlanRun.Run];
//   - "wait": it is never stopped.
//
// A chain none of whose runs has started is stopped whatever onDeploy says. When
// one may not be stopped the request is declined with [ReasonJobRunning], whose
// Detail names the job, and nothing is changed, except that a run which had
// ended by itself is recorded as ended. That is judged before anything is
// pulled, and again from what is carried out, before the first change.
//
// The runs are stopped before any other change. [JobRunRecord.StoppedByDeploy]
// is recorded with the request's ID, the container is stopped, and then the end
// with its log, so that no watcher is needed and one may run beside. Whoever
// asked first stopped the run. A container that the engine does not stop fails
// the request before it changes anything else; the watcher goes on stopping it.
//
// Unless the request is [Stop], [Down], [Remove] or [Teardown], the last run of a
// stopped chain has [JobRunRecord.ReplacementDue], also when the request fails
// later. Dill does not start it again: the caller does, with [JobStart] of
// [PlanRun.Named], which sets [JobRunRecord.Replacement] of every run that is
// due for the jobs it records.
//
// [Host.MarkMove] is refused while a run has a container. [Host.WriteSecret] and
// [Host.RemoveSecret] are not held back.
//
// # Asking before a stop
//
// A service's canStop hook names jobs that may say "not now". Before a request
// stops, replaces, restarts or removes the running container of such a service,
// the jobs of the request's recipe are run in order, and the first that does not
// exit 0 is that service's no. A job with runIn is run in the container that is
// there now; another runs in a container of its own, which is removed. A job
// named by several services is run once per look.
//
// A service that does not run is not asked, nor is one that is restarting, or
// stopped by Podman with a restart pending: nobody uses it. One that is paused
// cannot be asked, so its check fails. Going back after a failed update,
// [Host.Recover], a take-over and a service that the recipe no longer has are
// not asked, and a request without a recipe has nothing to ask.
//
// A service that shares the network of another is recreated or restarted with
// it, and so is asked too, before either is stopped.
//
// [Plan.Asks] names who would be asked; planning asks nothing, and it is no part
// of the Digest. [Plan.AsksFirst] names every service of the recipe that has a
// canStop hook. [ApplyRequest.StopAnyway] names services that are not asked.
// Every other service is asked, also after one said no, before anything is
// stopped: under the stack's lock, where the runs in the way are judged, before
// anything is pulled and again before the first change unless the yes is less
// than 10 s old.
//
// Any no declines the request with [ReasonNotNow] and changes nothing.
// [Error.NotNow] holds, for each service, the job and the last line it printed,
// which is a container's own text. CheckFailed marks a check that could not
// answer: it did not start, exited 126 or 127, or took longer than its timeout.
// An engine cannot end a command it runs in a container, so such a command may
// go on; the service is never stopped for it.
// A canceled request stops waiting in the same way.
//
// # Before a stop and after a start
//
// A service's beforeStop and afterStart hooks name jobs that may change things,
// run in order. A job with runIn is run in a container, as for canStop, and is
// a [StepExec]; it has five minutes unless the recipe gives it a timeout. One
// with an image is a job like any other. A job named by several services is run
// once.
//
// A job of either hook with runIn that takes longer than its timeout, or than
// the request's where that is shorter, has failed. The limit ends no command in
// a container: it may still run there, so a second try can run beside it. The
// time the jobs take is not counted in the deployment's time limit.
//
// beforeStop runs for the requests and services that canStop is asked of, once
// every service has said yes: after the request is recorded as running, and
// before anything is stopped, saved or replaced. All of the jobs run first, so
// the first that fails or cannot be run ends the request as failed with
// [ReasonJobFailed], and every service still runs. What the jobs before it did
// stays done. The Detail names the job, its service and the last
// line it printed; the rest is in [Host.FailedOutput]. For a service in
// [ApplyRequest.StopAnyway] the job runs too, and its failure is recorded and
// stops nothing.
//
// Only what the engine does not tell is unknown: a job of either hook whose
// answer was lost, or whose exit code the engine lost, leaves the outcome
// unknown, StopAnyway or not. For canStop such a job is a check that failed, as
// nothing has been changed then. A request canceled while a job runs ends as
// canceled requests do. What is started after a cancel still has its afterStart
// jobs run, each with five minutes at most.
//
// afterStart runs after every start of the service's container that Dill makes:
// created, replaced, started, restarted, started again after a save or a
// restore, and put back when a failed update goes back. It waits for the
// service to be ready and for its afterUp jobs. It does not run for a container
// that ran already and was left alone, nor in [Host.Recover]. A failure leaves
// what was applied and ends the request as failed, as one of afterUp does: it
// makes no update go back. In an update that has failed already, the Detail
// says both.
//
// A save or restore starts all that it stopped before it waits for any of them.
// One that does not become healthy has no afterStart jobs run. A [Save] is what
// it was all the same, and the Detail of the service's [Snapshot] says so; an
// update ends as one whose afterStart failed.
//
// [Plan.Hooks] lists both, with the phases "beforeStop" and "afterStart", of
// what runs when the plan is made and of what the plan starts. They recreate
// nothing and are in no label of a container.
//
// # Panics
//
// A panic in a goroutine Dill starts is recovered and returned as an error with
// [ReasonInternal]. If any change had started, the outcome is unknown, and
// declined if none had. The record never holds the panic's value. A panic in a
// goroutine started by a dependency cannot be recovered.
//
// # Environment, variables and secrets
//
// This package and everything it runs read nothing from the process
// environment: every path is a field of [Options], and Pkl receives only the
// variables of the request.
//
// Dill writes no variable value or secret value to logs. No API returns the
// content of a secret file or a hash of it.
//
// A [Plan] shows configuration values as the dill plan command does, with
// environment values redacted, so a variable used elsewhere, such as in an
// image tag, is visible there to the reviewer.
//
// # Drafts
//
// A recipe nobody has accepted, such as one a program proposed, is planned with
// [Request.Draft]. It is evaluated without the
// network and, on Linux, with [DraftMemoryLimit], which one large allocation can
// pass for a moment ([ValidateOptions.MemoryLimit]), so plan one at a time.
// Secret files that are missing are named and not refused, and the plan has no
// Digest. The caller decides which variables it is given: whoever reads the plan
// can see them, as above. [Validation.Needs] lists what a recipe asks of the
// host, for a review.
//
// # Moving a stack
//
// A stack moves to another host with its data in calls to both hosts. [Host.SurveyMove] on the old one and
// [Host.CheckMoveTarget] on the new one change nothing and give every
// [MoveReason] not to. After a [Down], [Host.MarkMove] on both keeps the stack
// from starting: requests are refused with [ReasonStackMoving]. For each item,
// the archive of [Host.ReadMoveData] goes to [Host.WriteMoveData], and
// [Host.VerifyMoveData] compares what arrived. [Host.FinishMove] on the new host
// needs all of them verified. The old host stays marked until [Host.CancelMove],
// which on the new host deletes what the move wrote and on the old one only the
// mark. While the old host is marked, [Host.KeptContainers] lists none there;
// where the mark is ended for another stack of the same name,
// [Host.CancelMoveForAnother] takes the moved one's off its record. After a
// failure or a restart, ask [Host.MoveStatus] and repeat the call.
//
// # Looking into a stack's data
//
// [Host.FilePlaces] lists the volumes and folders that
// a stack's containers have mounted, [Host.ListFiles] a folder in one and
// [Host.ReadFile] reads a file, or a folder as an archive. Nothing is changed and
// no link is followed. Files can hold secrets, and one that is written meanwhile
// can be read half old, half new.
//
// # Reasons for an invalid recipe
//
// A recipe that loads but cannot be used is refused with [ReasonInvalidConfig],
// or with a reason of its own where a consumer needs to tell the cases apart:
// [ReasonSecretUnavailable] for a recipe whose secret configuration or source is
// unavailable, with a fixed Detail that says no more, and [ReasonDataLeftBehind]
// for a bind source that would move away from data.
//
// # Detail text
//
// Fields named Detail, and [Diagnostic.Message], carry text from the engine or
// the evaluator. It is for people to read; only a [Reason] is meant to be
// branched on. It can contain configuration values. Before it leaves this
// package or reaches the journal, Dill removes every value it knows of each
// variable, container environment entry and mounted secret file, except values
// shorter than four bytes. The
// implementation is to be tested with planted values. This cannot catch a value
// that was encoded or cut before it was printed, so treat the text as
// sensitive.
package host
