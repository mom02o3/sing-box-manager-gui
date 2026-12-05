import type { SubscriptionExclusion } from '../api/subscriptionExclusions';
import type { Subscription } from '../store';

export function matchingExclusion(tag: string, profile?: SubscriptionExclusion): string | undefined {
  const name = tag.toLowerCase();
  return profile?.keywords.find(keyword => keyword && name.includes(keyword.toLowerCase()));
}

export function subscriptionsForGroups(subscriptions: Subscription[], profiles: SubscriptionExclusion[]): Subscription[] {
  const byID = new Map(profiles.map(profile => [profile.id, profile]));
  return subscriptions.map(subscription => {
    const profile = byID.get(subscription.exclusion_id ?? '');
    if (!profile) return subscription;
    const nodes = (subscription.nodes ?? []).filter(node => !matchingExclusion(node.tag, profile));
    return { ...subscription, nodes, node_count: nodes.length };
  });
}
