-- user_has_access_to_repository checks if a user is the owner of the given
-- repository or belongs to the organization which owns it.
create or replace function user_has_access_to_repository(p_user_id uuid, p_repository_name text)
returns boolean as $$
declare
    v_owner_user_id uuid;
    v_owner_organization_name text;
begin
    -- Get user or organization owning the repository
    select r.user_id, o.name into v_owner_user_id, v_owner_organization_name
    from repository r
    left join organization o using (organization_id)
    where r.name = p_repository_name;

    -- Check if the user doing the request is the owner or belongs to the
    -- organization which owns it
    if v_owner_organization_name is not null then
        return user_belongs_to_organization(p_user_id, v_owner_organization_name);
    end if;
    return coalesce(v_owner_user_id = p_user_id, false);
end
$$ language plpgsql;
