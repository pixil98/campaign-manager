# campaign-manager

Creates campaigns and manages who is in them. `mpr` will be its command line.

campaign-manager keeps no database. Its data lives in authentik groups, and
the other apps learn it from token claims that authentik builds from those
groups. campaign-manager is the only thing that writes it.

**This is a rewrite in progress.** So far there's the core,
`internal/campaign`: the data model and the operations on it, and
`internal/authentik`, which keeps that data in authentik groups. Still to
come:

- the wiki client, for each campaign's space
- the HTTP API, which checks each request's token with authentik
- the `mpr` command line
- the server command, which also runs the cleanup pass every minute

## The model

- **Campaign:** an organizing drive. campaign-manager generates its ID, 8
  random lowercase letters and digits, so the ID can't name the employer. It
  also has a display name, and is active or retired.
- **Roles:** what someone is in a campaign. Only campaign-manager knows about
  roles.
- **Permissions:** what the apps see. Each app decides what each one allows.
- **Admin:** global, and separate from campaign permissions.

What each role grants is in the code:

| Role    | Permissions         |
|---------|---------------------|
| officer | read, write, manage |
| member  | read, write         |

A retired campaign grants nothing, whatever the role, and keeps its members.

For each campaign and role there's a stored grant: the permissions holders of
that role get. It's derived from the table above and the campaign's state,
and it's stored so the apps can read it. Changing the table changes the
stored grants at the next cleanup pass.

## Who can do what

| Operation | Who |
|---|---|
| Create a campaign | admins |
| Retire a campaign | admins |
| List campaigns | admins see all; anyone else sees the ones they hold a permission in |
| List a campaign's members | admins, and anyone with `manage` in it |
| Give someone a role in a campaign | admins, and anyone with `manage` in it, while it's active |
| Remove someone from a campaign | admins, and anyone with `manage` in it |
| Ban someone | admins, since it deactivates their account everywhere |

Giving someone a role takes away any other role they hold in the campaign
first, so a failure part way leaves them with less access, not more.

## The cleanup pass

The store has no transactions, so a failure part way through an operation
can leave things half done. Operations are ordered so that a half-done one
grants nothing it shouldn't. The cleanup pass then finishes the job:

- It rewrites any stored grant that doesn't match the role table and its
  campaign's state.
- It stores any grant a campaign is missing.
- It changes grants in place and deletes nothing, because group membership
  is the only record of who is in a campaign.
- It reports what it can't safely fix, after emptying the permissions of
  anything that shouldn't grant any:
  - a grant whose campaign is missing
  - a grant for a role not in the table
  - two grants for one campaign and role. Adding someone to that role fails
    until the extra one is removed by hand, and removing someone takes them
    out of every copy.
  - anything the store finds wrong with how it keeps things itself, such as
    people added to a campaign's own group directly in Authentik

Creating and retiring campaigns, and the cleanup pass, wait for each other.
That only holds within one process, so only one campaign-manager runs at a
time.
