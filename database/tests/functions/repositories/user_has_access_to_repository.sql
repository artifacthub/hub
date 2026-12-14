-- Start transaction and plan tests
begin;
select plan(9);

-- Declare some variables
\set user1ID '00000000-0000-0000-0000-000000000001'
\set user2ID '00000000-0000-0000-0000-000000000002'
\set user3ID '00000000-0000-0000-0000-000000000003'
\set org1ID '00000000-0000-0000-0000-000000000001'
\set repo1ID '00000000-0000-0000-0000-000000000001'
\set repo2ID '00000000-0000-0000-0000-000000000002'

-- Seed some data
insert into "user" (user_id, alias, email)
values (:'user1ID', 'user1', 'user1@email.com');
insert into "user" (user_id, alias, email)
values (:'user2ID', 'user2', 'user2@email.com');
insert into "user" (user_id, alias, email)
values (:'user3ID', 'user3', 'user3@email.com');
insert into organization (organization_id, name, display_name, description, home_url)
values (:'org1ID', 'org1', 'Organization 1', 'Description 1', 'https://org1.com');
insert into user__organization (user_id, organization_id, confirmed) values(:'user1ID', :'org1ID', true);
insert into user__organization (user_id, organization_id, confirmed) values(:'user3ID', :'org1ID', false);
insert into repository (repository_id, name, display_name, url, repository_kind_id, user_id)
values (:'repo1ID', 'repo1', 'Repo 1', 'https://repo1.com', 0, :'user1ID');
insert into repository (repository_id, name, display_name, url, repository_kind_id, organization_id)
values (:'repo2ID', 'repo2', 'Repo 2', 'https://repo2.com', 0, :'org1ID');

-- Run some tests
select is(
    user_has_access_to_repository(:'user1ID', 'repo1'),
    true,
    'User1 should have access to repo1 as they own it'
);
select is(
    user_has_access_to_repository(:'user2ID', 'repo1'),
    false,
    'User2 should not have access to repo1 as it is owned by user1'
);
select is(
    user_has_access_to_repository(:'user1ID', 'repo2'),
    true,
    'User1 should have access to repo2 as they belong to the organization which owns it'
);
select is(
    user_has_access_to_repository(:'user2ID', 'repo2'),
    false,
    'User2 should not have access to repo2 as they do not belong to the organization which owns it'
);
select is(
    user_has_access_to_repository(:'user3ID', 'repo2'),
    false,
    'User3 should not have access to repo2 as their membership has not been confirmed'
);
select is(
    user_has_access_to_repository(:'user1ID', 'repo3'),
    false,
    'User1 should not have access to a repository that does not exist'
);
select is(
    user_has_access_to_repository(null, 'repo1'),
    false,
    'A null user should not have access to repo1'
);
select is(
    user_has_access_to_repository(null, 'repo2'),
    false,
    'A null user should not have access to repo2'
);
select is(
    user_has_access_to_repository(null, 'repo3'),
    false,
    'A null user should not have access to a repository that does not exist'
);

-- Finish tests and rollback transaction
select * from finish();
rollback;
