import { Link } from 'react-router'
import { buttonVariants } from '@chaimir/ui'
import { AppStatusScreen, type AppStatusScreenProps } from '../../components/AppStatusScreen'
import { useImmersive } from './context'

export function ImmersiveExitLink() {
  const { exitPath, exitLabel } = useImmersive()
  return (
    <Link to={exitPath} className={buttonVariants({ variant: 'on-dark' })}>
      {exitLabel}
    </Link>
  )
}

export function ImmersiveStatusScreen({ actions, ...props }: Omit<AppStatusScreenProps, 'placement'>) {
  return (
    <AppStatusScreen
      {...props}
      placement="immersive"
      actions={<>{actions}<ImmersiveExitLink /></>}
    />
  )
}
